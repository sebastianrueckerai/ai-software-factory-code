package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

func chatTurn(t *testing.T, s *factoryd.PGStore, repo, role string, at time.Time, ms ...int64) {
	t.Helper()
	var calls []factoryd.ChatToolCall
	for i, m := range ms {
		calls = append(calls, factoryd.ChatToolCall{ID: "c" + string(rune('a'+i)), Name: "read", Ms: m})
	}
	id, err := s.AddChatMessage(context.Background(), repo, "sebastian", factoryd.ChatMessage{Role: role, Content: "x", ToolCalls: calls})
	if err != nil {
		t.Fatal(err)
	}
	exec(t, s, `UPDATE chat_messages SET at = $2 WHERE id = $1`, id, at)
}

// Chat work sums the assistant's tool calls and their minutes; a user row and
// another project's rows count for none.
func TestChatWorkSumsTheAssistantsToolCalls(t *testing.T) {
	s := freshStore(t)
	chatTurn(t, s, "sf/code", "assistant", utc(10, 1, 9, 0), 300000, 180000)
	chatTurn(t, s, "sf/code", "assistant", utc(10, 8, 9, 0), 300000)
	chatTurn(t, s, "sf/code", "assistant", utc(9, 20, 9, 0), 60000)
	chatTurn(t, s, "sf/code", "user", utc(10, 2, 9, 0), 600000)
	chatTurn(t, s, "sf/other", "assistant", utc(10, 2, 9, 0), 600000)
	r := reportOf(t, s, "sf/code")
	// 2 + 1 calls, 5 + 3 + 5 = 13 minutes; previous 1 call of 1 minute; weeks count calls
	want := metrics.ChatWork{Calls: 3, Minutes: 13, PrevCalls: 1, PrevMinutes: 1, Weeks: [7]float64{0, 0, 0, 1, 0, 2, 1}}
	if r.ChatWork != want {
		t.Fatalf("chat work = %+v, want %+v", r.ChatWork, want)
	}
}
