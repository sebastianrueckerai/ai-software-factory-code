package messenger_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The chat's ask notifies its human as an escalation does: AddAsk queues its copy under the needs-you
// level and nothing for a human below it; the sender edits the copy once the ask is answered, and a repeated ask
// sends nothing twice.
func TestAChatAsksCopyIsQueuedForItsHumanSentEditedOnAnswerAndNotRepeated(t *testing.T) {
	r := newDeliverRig(t, "deliverasks")
	r.bind("anna", factoryd.VenueTelegram, "1")
	r.bind("bob", factoryd.VenueTelegram, "2")
	ask := func(login, content, proposal string, n int64, plan factoryd.PokeDelivery) int64 {
		t.Helper()
		m := factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: content, Choices: []string{"close it", "hold"}, Conversation: n, Proposal: proposal}
		id, err := r.s.AddAsk(r.ctx, "sf/code", login, m, plan)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	queued := func(ids ...int64) []string {
		var out []string
		for _, id := range ids {
			out = append(out, fmt.Sprint(r.rows(id)))
		}
		return out
	}
	// a Sender per pass: one chat gets one send a second by the sender's own clock
	pass := func() { r.pass(r.sender(map[string][]string{"sf/code": {"anna", "bob"}})) }
	took := func() []string {
		lines := r.tg.Lines()
		return lines[:len(lines):len(lines)]
	}

	plan := factoryd.AskPlan(r.tree, "sf/code", factoryd.ChatMessage{Kind: factoryd.MessageAsk})
	if plan.RowLevel != factoryd.LevelNeedsYou || !plan.On || !slices.Equal(plan.Derived, []string{"anna"}) {
		t.Fatalf("the ask's plan = %+v, want needs-you to the project's approvers", plan)
	}
	annas := ask("anna", "Keep the cache?", "", 1, plan)
	bobs := ask("bob", "Keep the cache?", "", 1, plan)
	off := plan
	off.On = false
	quiet := ask("anna", "Keep the cache, quietly?", "", 2, off)
	if err := r.s.PutProposal(r.ctx, factoryd.ChatProposal{Token: "ask-3", Kind: "ask", Repository: "sf/code", Login: "anna", Tool: "close",
		Args: json.RawMessage(`{"task_id":"t-m"}`), Choice: "close it", Conversation: 3}); err != nil {
		t.Fatal(err)
	}
	bound := ask("anna", "Close #5 now?", "ask-3", 3, plan)
	deliverEqual(t, "the queued copies", queued(annas, bobs, quiet, bound), []string{"1", "0", "0", "1"})

	pass()
	// the chat's rate holds the second send for a second
	r.exec(`UPDATE notify_deliveries SET next_try = now() WHERE state = 'pending'`)
	pass()
	deliverEqual(t, "the sends", took(), []string{
		"sendMessage 1 demo: Keep the cache? Open the project https://console.example/?project=demo#chat=1",
		"sendMessage 1 demo: Close #5 now? Open the project https://console.example/?project=demo#chat=3"})

	answered := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	for _, n := range []int64{1, 3} {
		r.exec(`INSERT INTO chat_messages (repository, login, role, content, conversation, at) VALUES ('sf/code', 'anna', 'user', 'keep it', $1, $2)`, n, answered)
	}
	before := len(took())
	pass()
	deliverEqual(t, "the settle edits", took()[before:], []string{
		"editMessageText 1 1 demo: Keep the cache? · answered by anna · 09:30 Open the project https://console.example/?project=demo#chat=1",
		"editMessageText 1 2 demo: Close #5 now? · answered by anna · 09:30 Open the project https://console.example/?project=demo#chat=3"})

	// a repeat of an ask in the same thread: the first copy was sent, so the repeat's copy is queued
	first := ask("anna", "Pick a name?", "", 4, plan)
	before = len(took())
	pass()
	repeat := ask("anna", "Pick a name?", "", 4, plan)
	deliverEqual(t, "the copies of the first ask and its repeat", queued(first, repeat), []string{"0", "1"})
	pass()
	deliverEqual(t, "the sends of an ask and its repeat", took()[before:], []string{
		"sendMessage 1 demo: Pick a name? Open the project https://console.example/?project=demo#chat=4"})

	// another ask in the thread, answered at once, supersedes the repeat: its sent copy is edited
	other := ask("anna", "Pick a colour?", "", 4, plan)
	r.exec(`UPDATE chat_messages SET at = $1 WHERE id = $2`, answered, other)
	before = len(took())
	pass()
	deliverEqual(t, "the copies once another ask supersedes the repeat", took()[before:], []string{
		"editMessageText 1 3 demo: Pick a name? · superseded · 09:30 Open the project https://console.example/?project=demo#chat=4",
		"sendMessage 1 demo: Pick a colour? Open the project https://console.example/?project=demo#chat=4"})
}
