package console

import (
	"fmt"
	"net/url"
	"testing"
)

// The watch tools (the concept's timers section): a thread stores its
// own subscription on a card and its one-shot timers, the card is
// resolved as every tool's card is, and a project at its cap gets the
// count named back.

// A project at its cap of watches and timers gets the count named back
// as a refusal, and the minutes and the note are bounded.
func TestSetTimerBoundsAndCap(t *testing.T) {
	r, f, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	f.mu.Lock()
	for i := range 16 {
		f.watches = append(f.watches, storedWatch{repository: "sf/code", login: s.user, taskID: fmt.Sprintf("t-cap-%d", i)})
	}
	f.mu.Unlock()
	g.replies = [][]string{{call(1, "watch_card", `{"task_id":"t-m"}`, "set_timer", `{"minutes":30,"note":"No room.","waits_for":"time"}`,
		"set_timer", `{"minutes":0,"note":"Too early.","waits_for":"time"}`, "set_timer", `{"minutes":30,"note":"","waits_for":"time"}`)}, {say("None set.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"watch the cache card and set three timers"}})
	equal(t, "stream", events, []string{
		`tool {"arguments":{"task_id":"t-m"},"duration_ms":0,"name":"watch_card",` +
			`"result":"Refused: this project's watches and timers are full: it holds 16 of 16, end one first"}`,
		`tool {"arguments":{"minutes":30,"note":"No room.","waits_for":"time"},"duration_ms":0,"name":"set_timer",` +
			`"result":"Refused: this project's watches and timers are full: it holds 16 of 16, end one first"}`,
		`tool {"arguments":{"minutes":0,"note":"Too early.","waits_for":"time"},"duration_ms":0,"name":"set_timer",` +
			`"result":"Refused: The timer is 1 to 1440 minutes from now."}`,
		`tool {"arguments":{"minutes":30,"note":"","waits_for":"time"},"duration_ms":0,"name":"set_timer",` +
			`"result":"Refused: The note is 1 to 200 characters."}`,
		`text {"text":"None set."}`,
		`done {}`})
}
