package console

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The watch tools (the concept's timers section): a thread stores its
// own subscription on a card and its one-shot timers, the card is
// resolved as every tool's card is, and a project at its cap gets the
// count named back.

// watch_card stores the thread's subscription, set_timer its timer, and
// unwatch_card ends the watch: the rows land on the calling thread.
func TestWatchToolsStoreOnTheThread(t *testing.T) {
	r, f, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{call(1, "watch_card", `{"task_id":"t-m"}`, "set_timer", `{"minutes":30,"note":"Check the build.","waits_for":"time"}`,
		"unwatch_card", `{"task_id":"t-m"}`)}, {say("Watch set and ended.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"watch the cache card, set a check, then stop watching"}})
	card := `#5 t-m \"Fix the cache. It drops entries.\"`
	equal(t, "stream", events, []string{
		`tool {"arguments":{"task_id":"t-m"},"duration_ms":0,"name":"watch_card","result":"Watching ` + card + `: its moves wake this thread."}`,
		`tool {"arguments":{"minutes":30,"note":"Check the build.","waits_for":"time"},"duration_ms":0,"name":"set_timer",` +
			`"result":"Timer set, 30 minutes from now: Check the build."}`,
		`tool {"arguments":{"task_id":"t-m"},"duration_ms":0,"name":"unwatch_card","result":"Watch ended on ` + card + `."}`,
		`text {"text":"Watch set and ended."}`,
		`done {}`})
	f.mu.Lock()
	watches, timers := len(f.watches), len(f.timers)
	due, note := f.timers[0].due, f.timers[0].note
	f.mu.Unlock()
	if watches != 0 {
		t.Fatalf("%d watches after the unwatch, want 0", watches)
	}
	if timers != 1 || note != "Check the build." {
		t.Fatalf("the stored timer = %d rows, note %q, want one with the note", timers, note)
	}
	if d := time.Until(due); d < 29*time.Minute || d > 31*time.Minute {
		t.Fatalf("the timer is due in %v, want 30 minutes", d)
	}
}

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

// A card another member's thread already watches takes no second watch:
// the answer names the watcher, one wake turn per card is one.
func TestWatchCardNamesTheWatcher(t *testing.T) {
	r, f, g := newChatRig(t)
	f.mu.Lock()
	f.watches = append(f.watches, storedWatch{"sf/code", "alice", "t-m", 1})
	f.mu.Unlock()
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{call(1, "watch_card", `{"task_id":"t-m"}`, "watch_card", `{"task_id":"#5"}`)}, {say("Twice refused.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"watch the cache card twice"}})
	card := `#5 t-m \"Fix the cache. It drops entries.\"`
	equal(t, "stream", events, []string{
		`tool {"arguments":{"task_id":"t-m"},"duration_ms":0,"name":"watch_card","result":"` + card +
			` is already watched by alice's thread: its moves wake that thread, which you can read."}`,
		`tool {"arguments":{"task_id":"#5"},"duration_ms":0,"name":"watch_card","result":"` + card +
			` is already watched by alice's thread: its moves wake that thread, which you can read."}`,
		`text {"text":"Twice refused."}`,
		`done {}`})
}

// set_timer says what the timer waits for. A timer that names a card in
// task_id is bound to it whatever it waits for, and replaces this thread's
// timer on the card, naming its note. A human timer needs an open ask in
// the thread, and the refusal names the action. An ask in the same reply
// holds the thread's ask, so the timer that follows it is set.
func TestSetTimerSaysWhatItWaitsFor(t *testing.T) {
	r, f, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{call(1, "set_timer", `{"minutes":30,"note":"Read the answer.","waits_for":"human"}`,
		"set_timer", `{"minutes":30,"note":"Check the card.","waits_for":"card","task_id":"t-m"}`,
		"set_timer", `{"minutes":30,"note":"Check the card.","waits_for":"time","task_id":"t-m"}`,
		"set_timer", `{"minutes":60,"note":"Check the merge.","waits_for":"time","task_id":"t-m"}`)}, {say("Set one.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"check the cache card in half an hour"}})
	card := `#5 t-m \"Fix the cache. It drops entries.\"`
	equal(t, "stream", events, []string{
		`tool {"arguments":{"minutes":30,"note":"Read the answer.","waits_for":"human"},"duration_ms":0,"name":"set_timer",` +
			`"result":"Refused: A timer that waits for the human needs an open ask in this thread, and this thread holds none. Ask with ` + "`ask`" + `, then set the timer in the same reply."}`,
		`tool {"arguments":{"minutes":30,"note":"Check the card.","waits_for":"card","task_id":"t-m"},"duration_ms":0,"name":"set_timer",` +
			`"result":"Refused: ` + "`waits_for`" + ` is time or human. A timer that names a card in ` + "`task_id`" + ` ends with the card."}`,
		`tool {"arguments":{"minutes":30,"note":"Check the card.","waits_for":"time","task_id":"t-m"},"duration_ms":0,"name":"set_timer",` +
			`"result":"Timer set, 30 minutes from now: Check the card. It ends with ` + card + `."}`,
		`tool {"arguments":{"minutes":60,"note":"Check the merge.","waits_for":"time","task_id":"t-m"},"duration_ms":0,"name":"set_timer",` +
			`"result":"Timer set, 60 minutes from now: Check the merge. It ends with ` + card + `. It replaced this thread's timer on the card, whose note was: Check the card."}`,
		`text {"text":"Set one."}`,
		`done {}`})
	f.mu.Lock()
	timers := slices.Clone(f.timers)
	f.mu.Unlock()
	if len(timers) != 1 || timers[0].taskID != "t-m" || timers[0].waitsFor != "time" || timers[0].note != "Check the merge." {
		t.Fatalf("the stored timers = %+v, want one on t-m waiting for its time with the second note", timers)
	}

	instructed(t, f, "sf/code", s.user, "ask")
	g.replies = [][]string{{call(1, "ask", `{"ask":"Keep the file or move the line?","choices":["keep the file","move the line"]}`,
		"set_timer", `{"minutes":60,"note":"Read the answer.","waits_for":"human"}`)}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"ask them, then read the answer"}})
	const set = "Timer set, 60 minutes from now, waiting for the human: Read the answer. " +
		"It fires at its time once this thread's ask has closed, not before. " +
		"A human's answer that starts a turn of this thread ends the timer, because that turn is its wake. " +
		"If the ask is still open at its time, the timer ends with no wake: the ask reached the human, and the human's answer starts the next turn."
	rows, _ := f.ChatMessages(t.Context(), "sf/code", s.user, 1, 100)
	said := ""
	for _, m := range rows {
		for _, c := range m.ToolCalls {
			if c.Name == "set_timer" && strings.Contains(c.Arguments, `"waits_for":"human"`) {
				said = c.Result
			}
		}
	}
	if said != set {
		t.Fatalf("set_timer waiting for the human said %q, want it to say when it fires", said)
	}
	f.mu.Lock()
	timers = slices.Clone(f.timers)
	f.mu.Unlock()
	if len(timers) != 2 || timers[1].waitsFor != "human" || timers[1].taskID != "" {
		t.Fatalf("the stored timers = %+v, want a second one waiting for the human", timers)
	}
}

// A human's row that starts a turn takes the timers of its own thread that wait for the
// human, and no other timer. A typed message, a press of an unbound choice and a refused press
// of the bound choice start such a turn. The press that ran starts none, and timers of another thread stay.
func TestAHumansRowTakesTheTimersThatWaitForTheHuman(t *testing.T) {
	const (
		conv  = 1
		other = 2
	)
	seed := func(t *testing.T, chat *fakeChat) {
		t.Helper()
		for _, c := range []int64{conv, other} {
			for _, tm := range []struct{ note, waits string }{{"Read the answer", factoryd.WaitsHuman}, {"Check the build", factoryd.WaitsTime}} {
				if _, err := chat.AddChatTimer(t.Context(), "sf/code", "sebastian", c, time.Now().Add(time.Hour), tm.note, "", tm.waits); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	timers := func(chat *fakeChat, c int64) []string {
		chat.mu.Lock()
		defer chat.mu.Unlock()
		var out []string
		for _, tm := range chat.timers {
			if tm.conversation == c {
				out = append(out, tm.note)
			}
		}
		return out
	}
	press := func(t *testing.T, r *rig, ck *http.Cookie, s *session, id, choice string) {
		t.Helper()
		code, events, _ := chatPost(t, r, ck, s, chatPath+"/answer", url.Values{"conversation": {strconv.FormatInt(conv, 10)}, "message": {id}, "choice": {choice}})
		if code != http.StatusOK {
			t.Fatalf("the press = %d: %v", code, events)
		}
	}
	for _, tc := range []struct {
		name string
		act  func(t *testing.T, r *rig, chat *fakeChat, g *chatGateway, ck *http.Cookie, s *session)
		want []string
	}{
		{"a typed message", func(t *testing.T, r *rig, chat *fakeChat, g *chatGateway, ck *http.Cookie, s *session) {
			askPress(t, r, chat, g, ck, s, "sebastian")
			seed(t, chat)
			g.replies = [][]string{{say("I read your words as the answer.")}}
			chatPost(t, r, ck, s, chatPath, url.Values{"message": {"close it, do it now"}})
		}, []string{"Check the build"}},
		{"a press of an unbound choice", func(t *testing.T, r *rig, chat *fakeChat, g *chatGateway, ck *http.Cookie, s *session) {
			id, err := chat.AddChatMessage(t.Context(), "sf/code", "sebastian", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk,
				Content: "One snapshot a night, or one an hour?", Choices: []string{"One a night", "One an hour"}, Conversation: conv})
			if err != nil {
				t.Fatal(err)
			}
			seed(t, chat)
			g.replies = [][]string{{say("One a night it is.")}}
			press(t, r, ck, s, strconv.FormatInt(id, 10), "One a night")
		}, []string{"Check the build"}},
		{"a refused press of the bound choice", func(t *testing.T, r *rig, chat *fakeChat, g *chatGateway, ck *http.Cookie, s *session) {
			id := askPress(t, r, chat, g, ck, s, "sebastian")
			r.tasks.set("", kernel.Task{ID: "t-m", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Repository: "linkshort/linkshort", IssueNumber: 5})
			seed(t, chat)
			g.replies = [][]string{{say("The card is gone, so nothing closes.")}}
			press(t, r, ck, s, strconv.FormatInt(id, 10), "close it")
		}, []string{"Check the build"}},
		{"a press of the bound choice that ran", func(t *testing.T, r *rig, chat *fakeChat, g *chatGateway, ck *http.Cookie, s *session) {
			id := askPress(t, r, chat, g, ck, s, "sebastian")
			seed(t, chat)
			g.replies = nil
			press(t, r, ck, s, strconv.FormatInt(id, 10), "close it")
		}, []string{"Read the answer", "Check the build"}},
		{"a wake", func(t *testing.T, r *rig, chat *fakeChat, g *chatGateway, ck *http.Cookie, s *session) {
			seed(t, chat)
			g.replies = [][]string{{say("Nothing to do.")}}
			if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "Wake: 1 ask waits.", nil); err != nil {
				t.Fatal(err)
			}
		}, []string{"Read the answer", "Check the build"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, chat, g := newChatRig(t)
			instructed(t, chat, "sf/code", "sebastian", "escalate")
			ck, s := r.loggedIn(t)
			tc.act(t, r, chat, g, ck, s)
			equal(t, "thread 1's timers", timers(chat, conv), tc.want)
			equal(t, "thread 2's timers", timers(chat, other), []string{"Read the answer", "Check the build"})
		})
	}
}
