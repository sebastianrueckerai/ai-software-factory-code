package console

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// gatedTurn is a chat turn of thread conv.
func gatedTurn(t *testing.T, conv int64) *turn {
	t.Helper()
	a := newAgentRig(t)
	var events []string
	trn := a.r.chatTurnOf(t, a.s, &events)
	trn.conv = conv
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

// instructed stores in login's current thread one assistant row that read
// the manuals of skills, as a thread that already holds their instructions.
func instructed(t *testing.T, chat *fakeChat, repository, login string, skills ...string) {
	t.Helper()
	var calls []factoryd.ChatToolCall
	for i, skill := range skills {
		calls = append(calls, factoryd.ChatToolCall{ID: "seed_" + strconv.Itoa(i), Name: policy.ToolManual, Arguments: `{"topic":"` + skill + `"}`})
	}
	if _, err := chat.AddChatMessage(t.Context(), repository, login, factoryd.ChatMessage{Role: "assistant", ToolCalls: calls}); err != nil {
		t.Fatal(err)
	}
}

const anAsk = `{"question":"Which of the two plans goes first?"}`

// The first call of a tool with instructions in a thread answers with the
// skill's text and does nothing; the second call, and the first call of the
// skill's other tool, run. A tool of another skill still has its first call.
func TestTheChatsGateHandsOutTheSkillOnce(t *testing.T) {
	trn := gatedTurn(t, 2)
	res, proposal, _ := trn.call(factoryd.OperatorCall{Name: "ask", Arguments: anAsk})
	if want := agentSkill(t, "escalate") + "\n\nNow call ask again, written this way."; res != want || proposal != "" || trn.handed != "escalate" {
		t.Fatalf("the first ask = %q (proposal %q, handed %q), want %q handed by escalate", res, proposal, trn.handed, want)
	}
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: "ask", Arguments: anAsk}); strings.Contains(res, "Now call") {
		t.Fatalf("the second ask = %q, want it to run", res)
	}
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: "escalate", Arguments: `{}`}); strings.Contains(res, "Now call") {
		t.Fatalf("escalate after ask's hand-out = %q, want it to run", res)
	}
	res, _, _ = trn.call(factoryd.OperatorCall{Name: "new_card", Arguments: `not json`})
	if want := agentSkill(t, "new_card") + "\n\nNow call new_card again, written this way."; res != want {
		t.Fatalf("the first new_card = %q, want %q", res, want)
	}
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: "edit", Arguments: `not json`}); res != "The arguments are no JSON object of edit's parameters." {
		t.Fatalf("edit after new_card's hand-out = %q, want it to run into its own refusal", res)
	}
}

func TestTheChatsGateIsLiftedByAManualReadAndByTheThreadsRows(t *testing.T) {
	trn := gatedTurn(t, 2)
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: policy.ToolManual, Arguments: `{"topic":"ask"}`}); res != agentSkill(t, "escalate") {
		t.Fatalf("manual of ask = %q, want the skill's body", res)
	}
	if res, _, _ := trn.call(factoryd.OperatorCall{Name: "ask", Arguments: anAsk}); strings.Contains(res, "Now call") {
		t.Fatalf("ask after the manual's read = %q, want it to run", res)
	}
	rows := []factoryd.ChatMessage{
		{Role: "assistant", ToolCalls: []factoryd.ChatToolCall{{Name: "new_card", Arguments: `{}`, Handed: "new_card"}, {Name: "costs", Arguments: `{}`}}},
		{Role: "assistant", ToolCalls: []factoryd.ChatToolCall{{Name: "escalate", Arguments: `{}`, Result: "Refused: escalate waits on the human's answer to the open ask."}}},
		{Role: "assistant", ToolCalls: []factoryd.ChatToolCall{{Name: policy.ToolManual, Arguments: `{"topic":"tables"}`}}},
	}
	if got := threadSkills(rows, policy.StepChange{}); len(got) != 2 || got[0] != "new_card" || got[1] != "tables" {
		t.Fatalf("threadSkills = %q, want new_card from the handed-out call and tables from the manual call, not escalate from a call refused before its hand-out", got)
	}
}
