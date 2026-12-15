package console

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// waitUntil polls ok for up to five seconds.
func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited 5 s for %s", what)
}

// A message sent while a turn that takes none runs, here a /compact, is stored
// as queued with its place. It starts its own turn when that one ends and reads
// the project then.
func TestChatTurnsSerialise(t *testing.T) {
	r, chat, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	seedTurns(t, chat, "a", "b", "c")
	g.hold, g.arrived = make(chan struct{}), make(chan struct{}, 4)
	g.replies = [][]string{{call(1, "board", `{}`)}, {say("second answer")}}
	type result struct {
		code   int
		events []string
		err    error
	}
	post := func(text string, into chan<- result) {
		code, events, _, err := postStream(r, ck, s, chatPath, url.Values{"message": {text}})
		into <- result{code, events, err}
	}
	first, second := make(chan result, 1), make(chan result, 1)
	go post("/compact", first)
	<-g.arrived
	go post("second", second)
	waitUntil(t, "the second message stored as queued", func() bool {
		chat.mu.Lock()
		defer chat.mu.Unlock()
		return slices.ContainsFunc(chat.msgs["sf/code sebastian"], func(m factoryd.ChatMessage) bool { return m.Queued })
	})
	if !r.c.turns.working(threadKey("sf/code", "sebastian", 1)) {
		t.Fatal("the thread does not show a turn in flight")
	}
	released := time.Now()
	close(g.hold)
	a, b := <-first, <-second
	if a.err != nil || b.err != nil {
		t.Fatal(a.err, b.err)
	}
	equal(t, "the first stream", []any{a.code, compactedRows(t, a.events), a.events[len(a.events)-1]}, []any{200, []int{2}, `done {}`})
	var kinds []string
	for _, e := range b.events {
		kind, _, _ := strings.Cut(e, " ")
		kinds = append(kinds, kind)
	}
	equal(t, "the second stream", []any{b.code, b.events[0], kinds, b.events[len(b.events)-2]},
		[]any{200, `queued {"position":1}`, []string{"queued", "tool", "text", "done"}, `text {"text":"second answer"}`})
	msgs, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, m := range msgs {
		order = append(order, m.Role+":"+m.Content)
	}
	equal(t, "the thread", order, []string{"user:a1", "assistant:a2", "user:b1", "assistant:b2", "user:c1", "assistant:c2", "user:second", "assistant:", "assistant:second answer"})
	equal(t, "the second turn's last message", contents(t, g.calls()[0])[4:], []string{"user second"})
	if read := msgs[7].ToolCalls[0].ReadAt; read.Before(released) {
		t.Fatalf("the queued turn's board read is stamped %v, before the turn ahead ended after %v", read, released)
	}
	if r.c.turns.working(threadKey("sf/code", "sebastian", 1)) {
		t.Fatal("the thread still shows a turn in flight after both ended")
	}
}
