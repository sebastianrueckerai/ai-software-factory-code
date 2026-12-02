package console

import (
	"os"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// gatedTurn is a chat turn of thread conv on a project whose project-agent
// step has the gate set to gate.
func gatedTurn(t *testing.T, conv int64, gate string) *turn {
	t.Helper()
	a := newAgentRig(t)
	var events []string
	trn := a.r.chatTurnOf(t, a.s, &events)
	trn.conv = conv
	trn.tree = policy.Tree{Projects: map[string]policy.ProjectConfig{trn.p.Name: {Repository: trn.p.Repository,
		Steps: map[string]policy.StepChange{"project-agent": {Gate: gate}}}}}
	return trn
}

func agentSkill(t *testing.T, name string) string {
	t.Helper()
	full, err := os.ReadFile("../prompts/skills/project-agent/" + name + ".md")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(strings.TrimSpace(string(full)), "\n\n")
	return body
}

func manualIndex(t *testing.T, trn *turn) string {
	t.Helper()
	res, _, _ := trn.call(factoryd.OperatorCall{Name: policy.ToolManual, Arguments: `{}`})
	return res
}

const anAsk = `{"question":"Which of the two plans goes first?"}`

// The first call of a gated tool in a gated thread answers with the skill's
// text and does nothing; the second call, and the first call of the
// skill's other tool, run. A tool of another skill still has its first call.
func TestTheChatsGateHandsOutTheSkillOnce(t *testing.T) {
	trn := gatedTurn(t, 2, "on")
	res, proposal, _ := trn.call(factoryd.OperatorCall{Name: "ask", Arguments: anAsk})
	if want := agentSkill(t, "ask") + "\n\nNow call ask again, written this way."; res != want || proposal != "" {
		t.Fatalf("the first ask = %q (proposal %q), want %q", res, proposal, want)
	}
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: "ask", Arguments: anAsk}); strings.Contains(res, "Now call") {
		t.Fatalf("the second ask = %q, want it to run", res)
	}
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: "escalate", Arguments: `{}`}); strings.Contains(res, "Now call") {
		t.Fatalf("escalate after ask's hand-out = %q, want it to run", res)
	}
	res, _, _ = trn.call(factoryd.OperatorCall{Name: "new_card", Arguments: `not json`})
	if want := agentSkill(t, "card-text") + "\n\nNow call new_card again, written this way."; res != want {
		t.Fatalf("the first new_card = %q, want %q", res, want)
	}
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: "edit", Arguments: `not json`}); res != "The arguments are no JSON object of edit's parameters." {
		t.Fatalf("edit after new_card's hand-out = %q, want it to run into its own refusal", res)
	}
}

func TestTheChatsGateIsLiftedByAManualReadAndByTheThreadsRows(t *testing.T) {
	trn := gatedTurn(t, 2, "on")
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: policy.ToolManual, Arguments: `{"topic":"ask"}`}); res != agentSkill(t, "ask") {
		t.Fatalf("manual of ask = %q, want the skill's body", res)
	}
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: "ask", Arguments: anAsk}); strings.Contains(res, "Now call") {
		t.Fatalf("ask after the manual's read = %q, want it to run", res)
	}
	rows := []factoryd.ChatMessage{
		{Role: "assistant", ToolCalls: []factoryd.ChatToolCall{{Name: "new_card", Arguments: `{}`}, {Name: "costs", Arguments: `{}`}}},
		{Role: "assistant", ToolCalls: []factoryd.ChatToolCall{{Name: policy.ToolManual, Arguments: `{"topic":"tables"}`}}},
	}
	if got := threadSkills(rows, policy.StepChange{Gate: "on"}); len(got) != 2 || got[0] != "card-text" || got[1] != "tables" {
		t.Fatalf("threadSkills = %q, want card-text from the new_card call and tables from the manual call", got)
	}
}

// A thread without the gate is today's thread. chance gives thread 2 the
// gate and thread 3 none: the SHA-256 of c-2 starts with 0x62, even, and
// that of c-3 with 0x6b, odd (sha256sum).
func TestTheChatsGateLeavesADirectThreadAlone(t *testing.T) {
	const factory = "Call manual with one of these topics:\nfactory: how the factory works: the card states, the gates, the process\n"
	const today = factory +
		"card-text: before new_card or edit\n" +
		"ask: before escalate or ask\n" +
		"tables: before a reply with a table"
	for name, tc := range map[string]struct {
		conv int64
		gate string
	}{"no gate key": {2, ""}, "off": {2, "off"}, "chance, odd hash": {3, "chance"}} {
		t.Run(name, func(t *testing.T) {
			trn := gatedTurn(t, tc.conv, tc.gate)
			if got := manualIndex(t, trn); got != today {
				t.Errorf("manual = %q, want today's %q", got, today)
			}
			if res, _, _ := trn.call(factoryd.OperatorCall{Name: "ask", Arguments: anAsk}); strings.Contains(res, "Now call") {
				t.Errorf("the first ask = %q, want it to run", res)
			}
		})
	}
	trn := gatedTurn(t, 2, "chance")
	if got, want := manualIndex(t, trn), factory+"tables: before a reply with a table"; got != want {
		t.Errorf("the gated manual = %q, want %q", got, want)
	}
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: "ask", Arguments: anAsk}); !strings.HasSuffix(res, "Now call ask again, written this way.") {
		t.Errorf("the first ask of thread 2 under chance = %q, want the hand-out", res)
	}
}
