package console

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
)

// seedThread puts login's rows on the code repository's thread n, n of
// their current conversation for 0.
func seedThread(t *testing.T, chat *messenger.Store, login string, n int64, rows ...messenger.ChatMessage) {
	t.Helper()
	for _, m := range rows {
		if n > 0 {
			m.Conversation = n
		}
		if _, err := chat.AddChatMessage(context.Background(), "sf/code", login, m); err != nil {
			t.Fatal(err)
		}
	}
}

// chat_search reads every thread of the project, every member's: a hit
// names its thread's owner and title, its excerpt runs to 100 bytes, and
// a 21st hit is counted but not shown.
func TestChatSearchFindsAcrossMembers(t *testing.T) {
	r, chat, g := newChatRig(t)
	other, err := chat.NewConversation(context.Background(), "sf/code", "controller")
	if err != nil {
		t.Fatal(err)
	}
	seedThread(t, chat, "sebastian", 0, messenger.ChatMessage{Role: "user", Content: "needle once"})
	seedThread(t, chat, "controller", other,
		messenger.ChatMessage{Role: "user", Content: "the shard plan"},
		messenger.ChatMessage{Role: "assistant", Content: "needle " + strings.Repeat("x", 300)})
	for i := range 19 {
		seedThread(t, chat, "controller", other, messenger.ChatMessage{Role: "assistant", Content: fmt.Sprintf("needle again %d", i)})
	}
	out := reads(t, r, g, "chat_search", `{"query":"needle"}`)
	if len(out) != 1 {
		t.Fatalf("%d tool results, want one", len(out))
	}
	hits := 0
	for _, line := range strings.Split(out[0], "\n") {
		if strings.HasPrefix(line, "thread ") {
			hits++
		}
	}
	// controller's thread is the project's newest, so its 20 hits fill
	// the cap and sebastian's own is the one counted but not shown
	equal(t, "the hits shown", hits, 20)
	if !strings.Contains(out[0], "thread "+strconv.FormatInt(other, 10)+" (controller's, the shard plan): row ") {
		t.Errorf("the hit names the thread's owner and title:\n%s", out[0])
	}
	if !strings.Contains(out[0], ": assistant: needle ") {
		t.Errorf("the hit carries its row's role and excerpt:\n%s", out[0])
	}
	if strings.Contains(out[0], strings.Repeat("x", 94)) {
		t.Errorf("the excerpt runs past 100 bytes:\n%s", out[0])
	}
	if !strings.Contains(out[0], "... and 1 more") {
		t.Errorf("the 21st hit is counted, not shown:\n%s", out[0])
	}
}
