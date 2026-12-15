package console

import (
	"strconv"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// instructed stores in login's current thread one assistant row that read
// the manuals of skills, as a thread that already holds their instructions.
func instructed(t *testing.T, chat *factoryd.PGStore, repository, login string, skills ...string) {
	t.Helper()
	var calls []factoryd.ChatToolCall
	for i, skill := range skills {
		calls = append(calls, factoryd.ChatToolCall{ID: "seed_" + strconv.Itoa(i), Name: policy.ToolManual, Arguments: `{"topic":"` + skill + `"}`})
	}
	if _, err := chat.AddChatMessage(t.Context(), repository, login, factoryd.ChatMessage{Role: "assistant", ToolCalls: calls}); err != nil {
		t.Fatal(err)
	}
}
