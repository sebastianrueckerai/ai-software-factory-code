package messenger_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The threads: one row per conversation with its title, state, inbox flag and current pointer.
// It covers the seen and clear markers, the lazy inbox and the hard delete's count, hand-derived
// from the plan's data model.
func TestAThreadHoldsItsMarkersQueueInboxAndDelete(t *testing.T) {
	s := chatStoreOf(t, "chat")
	if _, err := s.DB().Exec(`TRUNCATE chat_messages, chat_conversations, chat_seen, chat_proposals, tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	repo, login := "sf/code", "sebastian"

	// the first message lands in conversation 1 and marks it current
	for _, text := range []string{"What is stuck?", "Nothing: two cards run."} {
		if _, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "assistant", Content: text}); err != nil {
			t.Fatal(err)
		}
	}
	threads, err := s.Conversations(ctx, repo, login)
	if err != nil {
		t.Fatal(err)
	}
	if len(threads) != 1 || threads[0].Number != 1 || threads[0].Messages != 2 || threads[0].State != "active" || !threads[0].Current {
		t.Fatalf("threads = %+v, want one active current thread 1 with two messages", threads)
	}
	if n, _ := s.CurrentConversation(ctx, repo, login); n != 1 {
		t.Fatalf("CurrentConversation = %d, want 1", n)
	}

	// /new makes thread 2 the current one; its rows land there
	if n, err := s.NewConversation(ctx, repo, login); err != nil || n != 2 {
		t.Fatalf("NewConversation = %d, %v, want 2", n, err)
	}
	if _, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "user", Content: "Fresh start."}); err != nil {
		t.Fatal(err)
	}
	// seen: the member read thread 1; a late answer there marks it unread
	if err := s.MarkSeen(ctx, repo, login, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "assistant", Content: "Late answer.", Conversation: 1}); err != nil {
		t.Fatal(err)
	}
	threads, _ = s.Conversations(ctx, repo, login)
	for _, th := range threads {
		switch th.Number {
		case 1:
			if th.Unread != 1 || th.Current {
				t.Errorf("thread 1 = %+v, want one unread, not current after /new", th)
			}
		case 2:
			if th.Unread != 0 || !th.Current || th.Messages != 1 {
				t.Errorf("thread 2 = %+v, want current with its one message, a member's own", th)
			}
		}
	}
	if err := s.MarkSeen(ctx, repo, login, 1); err != nil {
		t.Fatal(err)
	}
	if th, ok, err := s.Conversation(ctx, repo, login, 1); err != nil || !ok || th.Unread != 0 || th.Unswept != 3 {
		t.Errorf("thread 1 after it was read = %+v, %v, %v, want no unread and three rows past the marker", th, ok, err)
	}

	// clear: the member's sweep of thread 1's rows in view; the marker
	// sits at the thread's newest row, a row that lands after it stays in
	// view, and a second sweep takes that row in
	if err := s.MarkCleared(ctx, repo, login, 1); err != nil {
		t.Fatal(err)
	}
	if th, ok, err := s.Conversation(ctx, repo, login, 1); err != nil || !ok || th.ClearedUpto != 4 || th.Unswept != 0 {
		t.Errorf("thread 1 after the sweep = %+v, %v, %v, want the marker at its newest row 4 and no row past it", th, ok, err)
	}
	if _, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "assistant", Content: "Later still.", Conversation: 1}); err != nil {
		t.Fatal(err)
	}
	if th, _, _ := s.Conversation(ctx, repo, login, 1); th.ClearedUpto != 4 || th.Unswept != 1 {
		t.Errorf("the marker = %d with %d rows past it after a late row, want it unmoved at 4 with one row past", th.ClearedUpto, th.Unswept)
	}
	if err := s.MarkCleared(ctx, repo, login, 1); err != nil {
		t.Fatal(err)
	}
	if th, _, _ := s.Conversation(ctx, repo, login, 1); th.ClearedUpto != 5 || th.Unswept != 0 {
		t.Errorf("the marker after the second sweep = %d with %d rows past it, want 5 and none", th.ClearedUpto, th.Unswept)
	}

	// a queued message and a queued poke wait as queued, the poke keeping
	// its kind, and move after the rows of the turn before them, in their
	// order, once their place comes
	q, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "user", Content: "And the second?", Conversation: 2, Queued: true})
	if err != nil {
		t.Fatal(err)
	}
	qp, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: "Filed #4.", Conversation: 2, Queued: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "assistant", Content: "The first answer.", Conversation: 2}); err != nil {
		t.Fatal(err)
	}
	order := func() []string {
		t.Helper()
		msgs, err := s.ChatMessages(ctx, repo, login, 2, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range msgs {
			out = append(out, fmt.Sprintf("%s:%s queued %t", m.Kind, m.Content, m.Queued))
		}
		return out
	}
	if got, want := order(), []string{":Fresh start. queued false", ":And the second? queued true", "poke:Filed #4. queued true",
		":The first answer. queued false"}; !slices.Equal(got, want) {
		t.Errorf("thread 2 while the turn runs = %q, want %q", got, want)
	}
	for _, id := range []int64{q, qp} {
		if _, err := s.StartQueued(ctx, repo, login, id); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := order(), []string{":Fresh start. queued false", ":The first answer. queued false", ":And the second? queued false",
		"poke:Filed #4. queued false"}; !slices.Equal(got, want) {
		t.Errorf("thread 2 = %q, want %q", got, want)
	}

	// rename, archive, restore
	if ok, err := s.RenameConversation(ctx, repo, login, 1, "The cache plans"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.ArchiveConversation(ctx, repo, login, 2, true); err != nil || !ok {
		t.Fatal(ok, err)
	}
	threads, _ = s.Conversations(ctx, repo, login)
	for _, th := range threads {
		if th.Number == 1 && th.Title != "The cache plans" {
			t.Errorf("thread 1 title = %q", th.Title)
		}
		if th.Number == 2 && th.State != "archived" {
			t.Errorf("thread 2 state = %q, want archived", th.State)
		}
	}
	if ok, err := s.ArchiveConversation(ctx, repo, login, 2, false); err != nil || !ok {
		t.Fatal(ok, err)
	}

	// the inbox: lazy-created once, the poke lands in it with its choices;
	// the archive left no current thread, so the next one, 3, gets its row
	// first and the inbox is 4
	n, err := s.EnsureInbox(ctx, repo, login)
	if err != nil || n != 4 {
		t.Fatalf("EnsureInbox = %d, %v, want 4", n, err)
	}
	if n, err := s.EnsureInbox(ctx, repo, login); err != nil || n != 4 {
		t.Fatalf("EnsureInbox again = %d, %v, want the same 4", n, err)
	}
	if n, err := s.CurrentConversation(ctx, repo, login); err != nil || n != 3 {
		t.Fatalf("the current thread = %d, %v, want 3", n, err)
	}
	// a member with no thread yet: their current thread gets its row
	// first, so the inbox never takes the number their first message uses
	if n, err := s.EnsureInbox(ctx, repo, "bob"); err != nil || n != 2 {
		t.Fatalf("bob's EnsureInbox = %d, %v, want 2", n, err)
	}
	if n, err := s.CurrentConversation(ctx, repo, "bob"); err != nil || n != 1 {
		t.Fatalf("bob's current thread = %d, %v, want 1", n, err)
	}
	poke := factoryd.ChatMessage{Role: "assistant", Kind: "poke", Content: "Card #9 waits on you.", Choices: []string{"Answer it", "Skip"}, Conversation: n}
	if _, err := s.AddChatMessage(ctx, repo, login, poke); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.ChatMessages(ctx, repo, login, n, 10)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("the inbox rows = %v, %v, want one", msgs, err)
	}
	if msgs[0].Kind != "poke" || len(msgs[0].Choices) != 2 {
		t.Errorf("the poke row = %+v, want kind poke with two choices", msgs[0])
	}

	// open switches the current thread
	if err := s.OpenConversation(ctx, repo, login, 1); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CurrentConversation(ctx, repo, login); n != 1 {
		t.Fatalf("CurrentConversation = %d, want 1 after the switch", n)
	}

	// the hard delete removes the member's rows, the thread and the seen
	// marker (the sweep's marker rides it), and answers the count (the
	// event is the console's to write)
	gone, _, err := s.DeleteConversation(ctx, repo, login, 1)
	if err != nil || gone != 4 {
		t.Fatalf("DeleteConversation = %d, %v, want 4 rows gone", gone, err)
	}
	if _, _, err := s.DeleteConversation(ctx, repo, login, n); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("deleting the inbox = %v, want ErrNotFound: the inbox stays", err)
	}
	if ok, err := s.ArchiveConversation(ctx, repo, login, n, true); err != nil || ok {
		t.Errorf("archiving the inbox = %v, %v, want refused", ok, err)
	}
	msgs, _ = s.ChatMessages(ctx, repo, login, 1, 10)
	if len(msgs) != 0 {
		t.Errorf("thread 1 rows = %v, want none", msgs)
	}
	threads, _ = s.Conversations(ctx, repo, login)
	for _, th := range threads {
		if th.Number == 1 {
			t.Errorf("thread 1 survived its delete: %+v", th)
		}
	}

	// the images ride the delete: their rows go in the thread's own
	// transaction, their ids answered for the objects' sweep
	img, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "user", Content: "look at img1", Conversation: 2})
	if err != nil {
		t.Fatal(err)
	}
	var want []int64
	for _, name := range []string{"img1", "img2"} {
		a, err := s.AddChatAttachment(ctx, repo, login, factoryd.ChatAttachment{Conversation: 2, MessageID: img,
			Name: name, FileName: name + ".png", ContentType: "image/png", Bytes: 70})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, a.ID)
	}
	if _, ids, err := s.DeleteConversation(ctx, repo, login, 2); err != nil || !slices.Equal(ids, want) {
		t.Fatalf("the delete's images = %v, %v, want %v", ids, err, want)
	}
	if left, err := s.ChatAttachments(ctx, repo, login, 2); err != nil || len(left) != 0 {
		t.Fatalf("thread 2's images after the delete = %v, %v, want none", left, err)
	}

	// a message whose image could not be stored is withdrawn whole: its
	// row, its image rows, the ids answered for the sweep
	keep, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "user", Content: "this one stays", Conversation: 3})
	if err != nil {
		t.Fatal(err)
	}
	half, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "user", Content: "look at img1", Conversation: 3})
	if err != nil {
		t.Fatal(err)
	}
	ha, err := s.AddChatAttachment(ctx, repo, login, factoryd.ChatAttachment{Conversation: 3, MessageID: half,
		Name: "img1", FileName: "shot.png", ContentType: "image/png", Bytes: 70})
	if err != nil {
		t.Fatal(err)
	}
	if ids, err := s.AbandonChatMessage(ctx, repo, login, 3, half); err != nil || !slices.Equal(ids, []int64{ha.ID}) {
		t.Fatalf("the withdrawn message's images = %v, %v, want [%d]", ids, err, ha.ID)
	}
	rows, err := s.ChatMessages(ctx, repo, login, 3, 10)
	if err != nil || len(rows) != 1 || rows[0].ID != keep {
		t.Fatalf("thread 3's rows after the withdrawal = %v, %v, want only the message that stays", rows, err)
	}
	if left, err := s.ChatAttachments(ctx, repo, login, 3); err != nil || len(left) != 0 {
		t.Fatalf("thread 3's images after the withdrawal = %v, %v, want none", left, err)
	}
}

// A press answers its own row alone, typed words every row before them: the ask's press closes the
// ask and leaves the poke before it open, the poke's own press closes the poke, and typed words
// close a later ask and poke both. ChatRequestsBefore and ChatAsks read the same rule.
func TestAPressAnswersItsOwnRowAndTypedWordsEveryRowBefore(t *testing.T) {
	s := chatStoreOf(t, "chat")
	ctx := t.Context()
	repo, login := "sf/code", "anna"
	add := func(m factoryd.ChatMessage) int64 {
		t.Helper()
		m.Conversation = 1
		id, err := s.AddChatMessage(ctx, repo, login, m)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	poke := add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: "#1 failed.", TaskID: "t-1", Choices: []string{"Try again", "Not now"}})
	ask := add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "Night or hour?", Choices: []string{"Night", "Hour"}})
	add(factoryd.ChatMessage{Role: "user", Content: "Night", Presses: ask})
	cut := add(factoryd.ChatMessage{Role: "assistant", Content: "Noted."})
	requests := func(before int64) []int64 {
		t.Helper()
		rows, err := s.ChatRequestsBefore(ctx, repo, login, 1, before)
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, m := range rows {
			got = append(got, m.ID)
		}
		return got
	}
	pressed := func() map[int64]bool {
		t.Helper()
		asks, err := s.ChatAsks(ctx, repo, login)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64]bool{}
		for _, a := range asks {
			out[a.ID] = !a.Pressed.IsZero()
		}
		return out
	}
	if got, want := requests(cut+1), []int64{poke}; !slices.Equal(got, want) {
		t.Errorf("the requests after the ask's press = %v, want %v", got, want)
	}
	if got, want := pressed(), map[int64]bool{poke: false}; !maps.Equal(got, want) {
		t.Errorf("the pokes pressed after the ask's press = %v, want %v", got, want)
	}
	add(factoryd.ChatMessage{Role: "user", Content: "Not now", Presses: poke})
	if got := requests(cut + 10); len(got) != 0 {
		t.Errorf("the requests after the poke's press = %v, want none", got)
	}
	if got, want := pressed(), map[int64]bool{poke: true}; !maps.Equal(got, want) {
		t.Errorf("the pokes pressed after the poke's press = %v, want %v", got, want)
	}
	later := add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: "#2 failed.", TaskID: "t-2", Choices: []string{"Try again", "Not now"}})
	add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "Keep it?", Choices: []string{"Yes", "No"}})
	end := add(factoryd.ChatMessage{Role: "user", Content: "Leave both for now."})
	if got := requests(end + 1); len(got) != 0 {
		t.Errorf("the requests after typed words = %v, want none", got)
	}
	if got, want := pressed(), map[int64]bool{poke: true, later: true}; !maps.Equal(got, want) {
		t.Errorf("the pokes pressed after typed words = %v, want %v", got, want)
	}
}
