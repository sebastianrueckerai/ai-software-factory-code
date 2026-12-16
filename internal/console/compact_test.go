package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
)

// seedTurns stores turns in sebastian's thread 1, each a member's line and
// the agent's answer: a1 a2, b1 b2, …
func seedTurns(t *testing.T, chat *messenger.Store, names ...string) {
	t.Helper()
	for _, n := range names {
		for _, m := range []messenger.ChatMessage{{Role: "user", Content: n + "1"}, {Role: "assistant", Content: n + "2"}} {
			m.Conversation = 1
			if _, err := chat.AddChatMessage(t.Context(), "sf/code", "sebastian", m); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// contents are a model call's messages after the system prompt, as
// "role content".
func contents(t *testing.T, call map[string]any) []string {
	t.Helper()
	var out []string
	for _, m := range messages(t, call)[1:] {
		out = append(out, m["role"].(string)+" "+m["content"].(string))
	}
	return out
}

// compactedRows is each compacted event's folded row count, in order.
func compactedRows(t *testing.T, events []string) []int {
	t.Helper()
	var out []int
	for _, e := range events {
		data, ok := strings.CutPrefix(e, "compacted ")
		if !ok {
			continue
		}
		var c struct{ Messages, Before, After int }
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			t.Fatal(err)
		}
		if c.After >= c.Before {
			t.Errorf("a compaction kept %d of %d estimated tokens: want fewer", c.After, c.Before)
		}
		out = append(out, c.Messages)
	}
	return out
}

// A piece whose answer comes back empty is folded in halves, in order: the second
// half folds over the first's summary. The model can spend its answer budget
// before its text, and less material leaves room for the text.
func TestChatCompactionHalvesAnEmptySummariser(t *testing.T) {
	r, chat, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	seedTurns(t, chat, "a", "b", "c")
	g.summaries = []string{"", "half one folded", "both folded"}
	code, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"/compact"}})
	equal(t, "the fold", []any{code, compactedRows(t, events)}, []any{200, []int{2}})
	equal(t, "the compaction calls", len(g.compacts), 3)
	equal(t, "the whole piece", messages(t, g.compacts[0])[1]["content"],
		"The summary so far:\n(none yet)\n\nThe turns after it:\nthe human: a1\nthe agent: a2\n")
	equal(t, "the first half", messages(t, g.compacts[1])[1]["content"],
		"The summary so far:\n(none yet)\n\nThe turns after it:\nthe human: a1\n")
	equal(t, "the second half over the first's summary", messages(t, g.compacts[2])[1]["content"],
		"The summary so far:\nhalf one folded\n\nThe turns after it:\nthe agent: a2\n")
	rec := r.do(httptest.NewRequest(http.MethodGet, chatPath, nil), ck)
	var got chatGetAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	equal(t, "the saved summary", got.Thread.Summary, "both folded")
}
