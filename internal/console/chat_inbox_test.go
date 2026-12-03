package console

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// failedPoke is the inbox's row of card id, issue n, failed on its
// checks, as the Poker writes it.
func failedPoke(id string, n int64) factoryd.ChatMessage {
	m, _ := factoryd.PokeOf(factoryd.Event{Kind: factoryd.EventTaskEnded, TaskID: id, Detail: map[string]any{"state": "failed", "reason": "checks: the checks failed on c1."}},
		factoryd.Task{ID: id, Kind: "agent", IssueNumber: n}, factoryd.Task{})
	return m
}

// inboxRows stores rows on login's inbox of the code repository, made
// first, and answers their ids in order.
func inboxRows(t *testing.T, chat *fakeChat, login string, rows ...factoryd.ChatMessage) []int64 {
	t.Helper()
	inbox, err := chat.EnsureInbox(t.Context(), "sf/code", login)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, m := range rows {
		m.Conversation = inbox
		id, err := chat.AddChatMessage(t.Context(), "sf/code", login, m)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func poke(content, task string) factoryd.ChatMessage {
	return factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: content, TaskID: task}
}

func escalation(content, task string) factoryd.ChatMessage {
	return factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageEscalation, Content: content, TaskID: task, Choices: []string{"Yes", "No"}}
}

// The inbox read is the reader's own inbox when the project pokes them,
// else the first poked human's, the one the Waker wakes; with no notify
// list the approvers are the poked humans, and with neither nobody is.
func TestChatInboxReadsTheVenueMembersInbox(t *testing.T) {
	for _, c := range []struct {
		notify     []string
		who, whose string
	}{
		{[]string{"alice", "bob"}, "sebastian", "alice"},
		{[]string{"alice", "bob"}, "bob", "bob"},
		{nil, "alice", "sebastian"},
	} {
		r, chat, g := newChatRig(t)
		r.repoWriters["sf/code"] = []string{"sebastian", "alice", "bob"}
		r.forgetWriters()
		r.projects.rows[0].Notify = c.notify
		ids := map[string]int64{}
		for _, login := range []string{"sebastian", "alice", "bob"} {
			ids[login] = inboxRows(t, chat, login, poke("for "+login, ""))[0]
		}
		memberLogin(t, r, c.who)
		out := reads(t, r, g, "inbox", `{}`)
		equal(t, c.who+"'s read", out[0], fmt.Sprintf("The inbox of %s on ai-software-factory-code:\n"+
			"%d 10-11 09:30Z poke: for %s (open)\nThat is the whole window.", c.whose, ids[c.whose], c.whose))
	}

	r, _, g := newChatRig(t)
	r.ledger.approvers = []string{}
	equal(t, "a project that pokes nobody", reads(t, r, g, "inbox", `{}`)[0],
		"No inbox serves ai-software-factory-code: its policy names no notify list and no approvers for the factory to poke.")
}

// A human nothing has poked has no inbox, and the read makes none: the
// reader's own, or the venue human's when the project pokes another.
func TestChatInboxNamesNoInboxYet(t *testing.T) {
	for _, c := range []struct {
		notify []string
		whose  string
	}{
		{nil, "sebastian"},
		{[]string{"alice"}, "alice"},
	} {
		r, chat, g := newChatRig(t)
		r.projects.rows[0].Notify = c.notify
		out := reads(t, r, g, "inbox", `{}`)
		equal(t, "the read of "+c.whose+"'s inbox", out[0], "No inbox exists yet for "+c.whose+" on ai-software-factory-code: nothing has poked it.")
		for _, login := range []string{"sebastian", "alice"} {
			list, err := chat.Conversations(t.Context(), "sf/code", login)
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(list, func(th factoryd.ChatConversation) bool { return th.Inbox }) {
				t.Fatalf("the read of %s's inbox made one for %s: %+v", c.whose, login, list)
			}
		}
	}
}

// A wake's ask in the inbox stands past the rows that answer nothing, a
// poke here: the inbox shows it open with its choices and the inbox read
// lists it open. A press answers it.
func TestChatInboxAskStandsPastAPoke(t *testing.T) {
	r, chat, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	inbox, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	g.replies = [][]string{{call(1, "ask", `{"ask":"Snapshots nightly?","choices":["Yes","No"]}`)}, {call(2, "ask", `{"ask":"Snapshots nightly?","choices":["Yes","No"]}`)}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", inbox, "wake_ask", "#13 asks about snapshots.", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	pokeID := inboxRows(t, chat, "sebastian", poke("#11 merged.", "t-r"))[0]
	path := chatPath + "?conversation=" + strconv.FormatInt(inbox, 10)
	ask := func() chatRow {
		t.Helper()
		msgs := chatRead(t, r, ck, path).Messages
		i := slices.IndexFunc(msgs, func(m chatRow) bool { return m.Kind == factoryd.MessageAsk })
		if i < 0 {
			t.Fatalf("the inbox holds no ask: %+v", msgs)
		}
		return msgs[i]
	}
	row := ask()
	equal(t, "the ask past the poke", []any{row.Settled, row.Choices}, []any{false, []string{"Yes", "No"}})
	out := reads(t, r, g, "inbox", `{}`)
	equal(t, "the inbox read", out[0], fmt.Sprintf("The inbox of sebastian on ai-software-factory-code:\n"+
		"%d 10-11 09:30Z ask: Snapshots nightly? (open)\n"+
		"%d 10-11 09:30Z poke #11: #11 merged. (seen)\n"+
		"%d 10-11 09:30Z assistant: called ask\n"+
		"%d 10-11 09:30Z wake turn: #13 asks about snapshots.\n"+
		"That is the whole window.", row.ID, pokeID, row.ID-1, row.ID-2))

	g.replies = [][]string{{say("Nightly, then.")}}
	if code, events, _ := chatPost(t, r, ck, s, chatPath+"/answer", url.Values{"conversation": {strconv.FormatInt(inbox, 10)},
		"message": {strconv.FormatInt(row.ID, 10)}, "choice": {"Yes"}}); code != http.StatusOK {
		t.Fatalf("the press = %d %v", code, events)
	}
	equal(t, "the ask after the press", ask().Settled, true)
}

// A failed card's “Try the failed card again” and “Not now” stand while
// they still apply: the thread read past the poke, a read again, the
// failure's events before its row and a comment after it leave it open
// with its buttons, where the poke without choices beside it reads seen,
// the inbox read lists it open, and the switcher's badge counts it once
// as needing the human, read or not, and its card as waiting. The human's
// press settles it at the press's time, and so does the first event after
// it that moves the card on, with its word, actor and time; the badge
// counts it no more.
func TestChatInboxChoicePokeStandsUntilItsCardMovesOn(t *testing.T) {
	moved := func(kind, actor string, min int) *factoryd.Event {
		return &factoryd.Event{Kind: kind, Actor: actor, At: at.Add(time.Duration(min) * time.Minute)}
	}
	for _, c := range []struct {
		name   string
		move   *factoryd.Event // nil and no parent: the human presses Not now at 09:50
		parent int             // minutes after 09:30 the card's parent ends, 0: no parent
		reason string
	}{
		{"a press of Not now", nil, 0, "answered by sebastian · 09:50"},
		{"a retry from the drawer", moved(factoryd.EventCardRetried, "sebastian", 10), 0, "moved on by sebastian · 09:40"},
		{"a close", moved(factoryd.EventCardClosed, "sebastian", 15), 0, "answered by sebastian · 09:45"},
		{"a status change", moved(factoryd.EventTaskStatus, factoryd.FactoryDecider, 20), 0, "moved on · 09:50"},
		{"the task's end", moved(factoryd.EventTaskEnded, factoryd.FactoryDecider, 25), 0, "moved on · 09:55"},
		{"the parent's end", nil, 28, "moved on · 09:58"},
	} {
		r, chat, g := newChatRig(t)
		ck, s := r.loggedIn(t)
		ctx := t.Context()
		r.tasks.mu.Lock()
		r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-f", Kind: "agent", Status: "failed",
			Repository: "sf/code", IssueNumber: 21}})
		if c.parent > 0 {
			r.tasks.tasks[len(r.tasks.tasks)-1].Parent = "t-p"
			r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-p", Kind: "agent", Status: "running",
				Repository: "sf/code", IssueNumber: 20}})
		}
		r.tasks.mu.Unlock()
		record := func(e factoryd.Event) {
			t.Helper()
			e.Repository, e.TaskID = "sf/code", "t-f"
			if _, err := r.events.Record(ctx, e); err != nil {
				t.Fatal(err)
			}
		}
		record(factoryd.Event{Kind: factoryd.EventTaskStatus, Actor: factoryd.FactoryDecider, At: at})
		record(factoryd.Event{Kind: factoryd.EventTaskEnded, Actor: factoryd.FactoryDecider, At: at})
		ids := inboxRows(t, chat, "sebastian", poke("#21 started.", "t-f"), failedPoke("t-f", 21))
		record(factoryd.Event{Kind: factoryd.EventCardCommented, Actor: "sebastian", At: at.Add(5 * time.Minute)})
		inbox, err := chat.EnsureInbox(ctx, "sf/code", "sebastian")
		if err != nil {
			t.Fatal(err)
		}
		path := chatPath + "?conversation=" + strconv.FormatInt(inbox, 10)
		// the badge's needs-you, new and waits-you sides
		badge := func() []int64 {
			t.Helper()
			rec := r.do(httptest.NewRequest(http.MethodGet, chatPath+"/conversations", nil), ck)
			var list []factoryd.ChatConversation
			if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
				t.Fatal(rec.Code, err)
			}
			i := slices.IndexFunc(list, func(th factoryd.ChatConversation) bool { return th.Inbox })
			if i < 0 {
				t.Fatalf("the list = %+v, want the inbox", list)
			}
			return []int64{list[i].NeedsYou, list[i].NewRows, list[i].WaitsYou}
		}
		equal(t, c.name+": the unread inbox's badge", badge(), []int64{1, 1, 1})
		chatRead(t, r, ck, path)
		msgs := chatRead(t, r, ck, path).Messages
		equal(t, c.name+": the inbox read again", []any{msgs[0].Settled, msgs[0].Reason, msgs[1].Settled, msgs[1].Reason, msgs[1].Choices},
			[]any{true, "seen", false, "", []string{"Try the failed card again", "Not now"}})
		equal(t, c.name+": the inbox tool", reads(t, r, g, "inbox", `{}`)[0], fmt.Sprintf("The inbox of sebastian on ai-software-factory-code:\n"+
			"%d 10-11 09:30Z poke #21: #21 failed: the checks failed on c1. (open)\n"+
			"%d 10-11 09:30Z poke #21: #21 started. (seen)\n"+
			"That is the whole window.", ids[1], ids[0]))
		equal(t, c.name+": the read inbox's badge", badge(), []int64{1, 0, 1})
		switch {
		case c.move != nil:
			record(*c.move)
		case c.parent > 0:
			r.tasks.mu.Lock()
			end := at.Add(time.Duration(c.parent) * time.Minute)
			p := &r.tasks.tasks[slices.IndexFunc(r.tasks.tasks, func(b factoryd.BoardTask) bool { return b.ID == "t-p" })]
			p.Status, p.FinishedAt = "done", &end
			r.tasks.mu.Unlock()
		default:
			chat.mu.Lock()
			chat.now = func() time.Time { return at.Add(20 * time.Minute) }
			chat.mu.Unlock()
			g.replies = [][]string{{say("It stays failed.")}}
			if code, events, _ := chatPost(t, r, ck, s, chatPath+"/answer", url.Values{"conversation": {strconv.FormatInt(inbox, 10)},
				"message": {strconv.FormatInt(ids[1], 10)}, "choice": {"Not now"}}); code != http.StatusOK {
				t.Fatalf("%s: the press = %d %v", c.name, code, events)
			}
		}
		msgs = chatRead(t, r, ck, path).Messages
		equal(t, c.name+": the poke after", []any{msgs[1].Settled, factoryd.SettleLine(msgs[1].Reason, msgs[1].SettledAt)}, []any{true, c.reason})
		equal(t, c.name+": the badge after", badge(), []int64{0, 0, 0})
	}
}

// The parent's end settles a choice poke as moved on, at the row's birth
// when the parent ended first, and a press or a card move before it wins.
func TestChoiceSettleTakesTheParentsEnd(t *testing.T) {
	born := time.Date(2026, 11, 9, 20, 0, 0, 0, time.UTC)
	m := failedPoke("t-f", 21)
	m.At = born
	moved := []factoryd.Event{{ID: 7, Kind: factoryd.EventCardRetried, Actor: "anna", At: born.Add(10 * time.Minute)}}
	for _, c := range []struct {
		name    string
		pressed time.Duration // after the row's birth, 0: no press
		events  []factoryd.Event
		parent  time.Duration // after the row's birth, 0: the parent runs
		want    string
	}{
		{"the parent runs", 0, nil, 0, ""},
		{"the parent ends later", 0, nil, 30 * time.Minute, "moved on · 20:30"},
		{"the parent ended before the row", 0, nil, -time.Hour, "moved on · 20:00"},
		{"a press before the parent's end", 5 * time.Minute, nil, 30 * time.Minute, "answered by anna · 20:05"},
		{"a press after the parent's end", 40 * time.Minute, nil, 30 * time.Minute, "moved on · 20:30"},
		{"a retry before the parent's end", 0, moved, 30 * time.Minute, "moved on by anna · 20:10"},
		{"the parent's end before a retry", 0, moved, 5 * time.Minute, "moved on · 20:05"},
	} {
		var pressed, parent time.Time
		if c.pressed != 0 {
			pressed = born.Add(c.pressed)
		}
		if c.parent != 0 {
			parent = born.Add(c.parent)
		}
		s := choiceSettle(m, pressed, c.events, parent, "anna")
		got := ""
		if !s.Open {
			got = factoryd.SettleLine(s.Word, s.At)
			if s.By != "" {
				got = factoryd.SettleLine(s.Word+" by "+s.By, s.At)
			}
		}
		equal(t, c.name, got, c.want)
	}
}

// An open ask leads the first page whatever its age, then the rest newest
// first: #13 waits on a human, the two pokes about #11 nobody has read. A
// page below before leaves the ask out, though it is older.
func TestChatInboxListsOpenAsksFirst(t *testing.T) {
	r, chat, g := newChatRig(t)
	ids := inboxRows(t, chat, "sebastian",
		escalation("#13 needs you: Use a replica?", "t-e"),
		poke("#11 started.", "t-r"),
		poke("#11 merged.", "t-r"))
	out := reads(t, r, g, "inbox", `{}`, "inbox", fmt.Sprintf(`{"before":%d}`, ids[2]))
	equal(t, "the first page", out[0], fmt.Sprintf("The inbox of sebastian on ai-software-factory-code:\n"+
		"%d 10-11 09:30Z escalation #13: #13 needs you: Use a replica? (open)\n"+
		"%d 10-11 09:30Z poke #11: #11 merged. (open)\n"+
		"%d 10-11 09:30Z poke #11: #11 started. (open)\n"+
		"That is the whole window.", ids[0], ids[2], ids[1]))
	equal(t, "below the newest poke", out[1], fmt.Sprintf("The inbox of sebastian on ai-software-factory-code:\n"+
		"%d 10-11 09:30Z poke #11: #11 started. (open)\n"+
		"That is the whole window.", ids[1]))
}

// query keeps the rows that hold it in any case, a query that holds in
// no row says so, and one out of 2 to 200 characters is refused.
func TestChatInboxFiltersByQuery(t *testing.T) {
	r, chat, g := newChatRig(t)
	ids := inboxRows(t, chat, "sebastian",
		poke("#11 started.", "t-r"),
		poke("#11 MERGED into main.", "t-r"),
		poke("#5 queued.", "t-m"),
		poke("#5 merged at last.", "t-m"))
	out := reads(t, r, g, "inbox", `{"query":"Merged"}`, "inbox", `{"query":"replica"}`)
	equal(t, "the hits", out[0], fmt.Sprintf("The inbox of sebastian on ai-software-factory-code:\n"+
		"%d 10-11 09:30Z poke #5: #5 merged at last. (open)\n"+
		"%d 10-11 09:30Z poke #11: #11 MERGED into main. (open)\n"+
		"That is the whole window.", ids[3], ids[1]))
	equal(t, "no hit", out[1], "The inbox of sebastian on ai-software-factory-code:\n"+
		`no row holds "replica"`+"\nThat is the whole window.")
	for _, q := range []string{"m", strings.Repeat("m", 201)} {
		code, msg := refused(t, r, "inbox", toolInput{Query: q})
		equal(t, fmt.Sprintf("a query of %d characters", len(q)), []any{code, msg}, []any{http.StatusBadRequest, "The query is 2 to 200 characters."})
	}
}

// A page holds 20 rows besides the open asks and names the id the next
// one reads below; the last page says the window ends, and a page below
// the oldest row is empty. A failed card's open answers, older
// than 25 pokes, leads the first page as an open ask does and never shows
// again. The open asks, 25 of them between 23 pokes, fill the first page
// whole and never show again.
func TestChatInboxPagesWithBefore(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-f", Kind: "agent", Status: "failed",
		Repository: "sf/code", IssueNumber: 21}})
	r.tasks.mu.Unlock()
	failed := inboxRows(t, chat, "sebastian", failedPoke("t-f", 21))[0]
	var rows []factoryd.ChatMessage
	for i := range 25 {
		rows = append(rows, poke(fmt.Sprintf("poke %d", i), ""))
	}
	ids := inboxRows(t, chat, "sebastian", rows...)
	line := func(i int) string { return fmt.Sprintf("%d 10-11 09:30Z poke: poke %d (open)", ids[i], i) }
	var first, second []string
	for i := 24; i >= 5; i-- {
		first = append(first, line(i))
	}
	for i := 4; i >= 0; i-- {
		second = append(second, line(i))
	}
	head := "The inbox of sebastian on ai-software-factory-code:\n"
	out := reads(t, r, g, "inbox", `{}`)
	equal(t, "page one", out[0], head+fmt.Sprintf("%d 10-11 09:30Z poke #21: #21 failed: the checks failed on c1. (open)\n", failed)+
		strings.Join(first, "\n")+fmt.Sprintf("\nbefore=%d reads on.", ids[5]))
	out = reads(t, r, g, "inbox", fmt.Sprintf(`{"before":%d}`, ids[5]), "inbox", fmt.Sprintf(`{"before":%d}`, ids[0]))
	equal(t, "page two", out[0], head+strings.Join(second, "\n")+"\nThat is the whole window.")
	equal(t, "below the oldest row", out[1], head+fmt.Sprintf("no row older than row %d\nThat is the whole window.", ids[0]))

	r, chat, g = newChatRig(t)
	rows = nil
	var askAt, pokeAt []int
	for i := range 25 {
		askAt = append(askAt, len(rows))
		rows = append(rows, escalation(fmt.Sprintf("ask %d", i), "t-e"))
		if i < 23 {
			pokeAt = append(pokeAt, len(rows))
			rows = append(rows, poke(fmt.Sprintf("poke %d", i), ""))
		}
	}
	ids = inboxRows(t, chat, "sebastian", rows...)
	ask := func(i int) string {
		return fmt.Sprintf("%d 10-11 09:30Z escalation #13: ask %d (open)", ids[askAt[i]], i)
	}
	pokeLine := func(i int) string { return fmt.Sprintf("%d 10-11 09:30Z poke: poke %d (open)", ids[pokeAt[i]], i) }
	first, second = nil, nil
	for i := 24; i >= 0; i-- {
		first = append(first, ask(i))
	}
	for i := 22; i >= 3; i-- {
		first = append(first, pokeLine(i))
	}
	for i := 2; i >= 0; i-- {
		second = append(second, pokeLine(i))
	}
	out = reads(t, r, g, "inbox", `{}`, "inbox", fmt.Sprintf(`{"before":%d}`, ids[pokeAt[3]]))
	equal(t, "the asks' first page", out[0], head+strings.Join(first, "\n")+fmt.Sprintf("\nbefore=%d reads on.", ids[pokeAt[3]]))
	equal(t, "the pokes past it", out[1], head+strings.Join(second, "\n")+"\nThat is the whole window.")
}

// A settled ask reads its reason line as the page shows it: #13's answer
// an hour after the row, #11's card no longer waiting on a human with no
// event since the row.
func TestChatInboxNamesSettledReasons(t *testing.T) {
	r, chat, g := newChatRig(t)
	ids := inboxRows(t, chat, "sebastian",
		escalation("#13 needs you: Use a replica?", "t-e"),
		escalation("#11 needs you: rebase?", "t-r"))
	if _, err := r.events.Record(t.Context(), factoryd.Event{Repository: "sf/code", TaskID: "t-e", Kind: factoryd.EventQuestionAnswered,
		Actor: "sebastian", Via: factoryd.ViaButton, At: at.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	out := reads(t, r, g, "inbox", `{}`)
	equal(t, "the read", out[0], fmt.Sprintf("The inbox of sebastian on ai-software-factory-code:\n"+
		"%d 10-11 09:30Z escalation #11: #11 needs you: rebase? (moved on · 09:30)\n"+
		"%d 10-11 09:30Z escalation #13: #13 needs you: Use a replica? (answered by sebastian · 10:30)\n"+
		"That is the whole window.", ids[1], ids[0]))
}

// An ended card's newest rows are read too: the monitor's ask that asks
// its issue closed stays open while no row names its case, and another
// monitor's ask on that card moves on.
func TestChatAskFactsReadAnEndedCardsNewestRows(t *testing.T) {
	r, _, _ := newChatRig(t)
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-d", Kind: "agent", Status: "done", Repository: "sf/code", IssueNumber: 17}})
	var rows []factoryd.ChatMessage
	asks := map[string]string{"issue_open_after_end": "This card ended, and its issue is still open. Close the issue?", "checkin_cut": "This card's last session went unjudged because its check ended early."}
	for i, flag := range []string{"issue_open_after_end", "checkin_cut"} {
		question := asks[flag]
		if _, err := r.events.Record(t.Context(), factoryd.Event{Repository: "sf/code", TaskID: "t-d", Kind: factoryd.EventQuestionAsked, Actor: factoryd.FactoryDecider,
			Via: factoryd.ViaFactoryd, At: at, Detail: map[string]any{"question": question, "case_id": float64(21 + i), "case_kind": string(factoryd.CaseMonitorFlag), "flag": flag}}); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, factoryd.ChatMessage{Kind: factoryd.MessageEscalation, BirthKind: factoryd.EventQuestionAsked, TaskID: "t-d", At: at.Add(time.Second),
			Content: "#17 needs you: " + question})
	}
	statuses, events, _ := askFacts(t.Context(), r.c, []string{"t-d"}, nil)
	var words []string
	for _, m := range rows {
		words = append(words, factoryd.SettleOf(m, events["t-d"], statuses["t-d"], false).Word)
	}
	if !slices.Equal(words, []string{"", "moved on"}) {
		t.Fatalf("the ended card's monitor asks settle as %q, want the issue's open and the other moved on", words)
	}
}

// A row names what wrote it: the Waker's note a wake turn, the turn's
// rows their role, a round of calls without words the tools it called.
// Its words run on one line, cut at 100 bytes.
func TestChatInboxNamesEachRowsKind(t *testing.T) {
	r, chat, g := newChatRig(t)
	ids := inboxRows(t, chat, "sebastian",
		factoryd.ChatMessage{Role: "user", BirthKind: "wake_ask", Content: "Cards moved:\n#13 waits on you."},
		factoryd.ChatMessage{Role: "assistant", ToolCalls: []factoryd.ChatToolCall{{ID: "c1", Name: "card"}, {ID: "c2", Name: "board"}}},
		factoryd.ChatMessage{Role: "assistant", Content: "I read #13."},
		poke(strings.Repeat("x", 300), ""))
	out := reads(t, r, g, "inbox", `{}`)
	equal(t, "the read", out[0], fmt.Sprintf("The inbox of sebastian on ai-software-factory-code:\n"+
		"%d 10-11 09:30Z poke: %s… (open)\n"+
		"%d 10-11 09:30Z assistant: I read #13.\n"+
		"%d 10-11 09:30Z assistant: called card, board\n"+
		"%d 10-11 09:30Z wake turn: Cards moved: #13 waits on you.\n"+
		"That is the whole window.", ids[3], strings.Repeat("x", 100), ids[2], ids[1], ids[0]))
}
