package messenger_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
)

// The threads: one row per conversation with its title, state, inbox flag and current pointer.
// It covers the seen and clear markers, the lazy inbox and the hard delete's count, hand-derived
// from the plan's data model.
func TestAThreadHoldsItsMarkersQueueInboxAndDelete(t *testing.T) {
	s := pgStore(t, "chat_threads", "")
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

// Opening the inbox is refused as no thread to open: the inbox is the
// factory's thread, never a human's current one, and the current flag
// stays on their thread 1.
func TestOpeningTheInboxIsRefused(t *testing.T) {
	s := pgStore(t, "chat_open_inbox", "")
	if _, err := s.DB().Exec(`TRUNCATE chat_messages, chat_conversations CASCADE`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	repo, login := "sf/code", "sebastian"
	if _, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "user", Content: "hello"}); err != nil {
		t.Fatal(err)
	}
	inbox, err := s.EnsureInbox(ctx, repo, login)
	if err != nil || inbox != 2 {
		t.Fatalf("EnsureInbox = %d, %v, want 2", inbox, err)
	}
	if err := s.OpenConversation(ctx, repo, login, inbox); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("OpenConversation of the inbox = %v, want ErrNotFound", err)
	}
	if n, err := s.CurrentConversation(ctx, repo, login); err != nil || n != 1 {
		t.Fatalf("the current thread = %d, %v, want 1", n, err)
	}
}

// The inbox is never current, by a check on its row. A human whose current row was the inbox
// loses the flag and lands on the next thread, and a write that sets the flag again fails
// on the check.
func TestTheInboxNeverCurrentMigrationMovesTheFlagOffTheInbox(t *testing.T) {
	ctx := t.Context()
	s := pgStore(t, "chat_inbox_never_current", "")
	if _, err := s.DB().Exec(`TRUNCATE chat_messages, chat_conversations CASCADE`); err != nil {
		t.Fatal(err)
	}
	repo, login := "sf/code", "sebastian"
	if _, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "user", Content: "hello"}); err != nil {
		t.Fatal(err)
	}
	if inbox, err := s.EnsureInbox(ctx, repo, login); err != nil || inbox != 2 {
		t.Fatalf("EnsureInbox = %d, %v, want 2", inbox, err)
	}
	const inboxCurrent = `UPDATE chat_conversations SET current = inbox WHERE repository = 'sf/code' AND login = 'sebastian'`
	for _, q := range []string{
		`ALTER TABLE chat_conversations DROP CONSTRAINT chat_conversations_inbox_never_current`,
		inboxCurrent,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261114103000_inbox_never_current.sql'`,
	} {
		if _, err := s.DB().ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if n, err := s.CurrentConversation(ctx, repo, login); err != nil || n != 2 {
		t.Fatalf("the current thread before the migration = %d, %v, want the inbox 2", n, err)
	}
	if err := schema.Migrate(ctx, s.DB()); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CurrentConversation(ctx, repo, login); err != nil || n != 3 {
		t.Fatalf("the current thread after the migration = %d, %v, want 3", n, err)
	}
	_, err := s.DB().ExecContext(ctx, inboxCurrent)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.ConstraintName != "chat_conversations_inbox_never_current" {
		t.Fatalf("setting the inbox current = %v, want the check chat_conversations_inbox_never_current", err)
	}
}

// A compaction is kept on its thread and counted; the thread's newest
// operator call after a time is its token projection, and its calls of
// every purpose sum to its totals (roadmap 239).
func TestACompactionIsKeptAndTheThreadsTokensAreProjected(t *testing.T) {
	s := pgStore(t, "chat_thread_tokens", "")
	if _, err := s.DB().Exec(`TRUNCATE chat_messages, chat_conversations, chat_seen, audit CASCADE`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := s.AddChatMessage(ctx, "sf/code", "anna", factoryd.ChatMessage{Role: "user", Content: "hello"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSummary(ctx, "sf/code", "anna", 1, factoryd.ThreadSummary{Text: "the summary", Model: "pulse", Upto: 1, Before: 900, After: 120}); err != nil {
		t.Fatal(err)
	}
	th, ok, err := s.Conversation(ctx, "sf/code", "anna", 1)
	if err != nil || !ok || th.Summary != "the summary" || th.SummaryUpto != 1 || th.Compactions != 1 || th.SummaryAt.IsZero() {
		t.Fatalf("thread 1 = %+v, %v, %v: want its summary up to row 1, counted once", th, ok, err)
	}
	thread := "sf/code:anna:1"
	at := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		kind, thread string
		prompt, out  int
		eur          float64
		minutes      int
	}{
		{"operator", thread, 1000, 200, 0.01, 0},
		{"compact", thread, 3000, 300, 0.001, 1},
		{"operator", thread, 4000, 500, 0.02, 2},
		{"operator", "sf/code:anna:2", 9000, 900, 0.5, 3},
		{"operator", thread, 0, 0, 0, 4}, // a refusal: no tokens
	} {
		if _, err := s.DB().Exec(`INSERT INTO audit (task_id, decision, reason, model_alias, kind, thread, prompt_tokens, output_tokens, call_cost_eur, ts)
			VALUES ('t-chat', 'allowed', '', 'operator', $1, $2, $3, $4, $5, $6)`, row.kind, row.thread, row.prompt, row.out, row.eur, at.Add(time.Duration(row.minutes)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		since time.Time
		want  int
	}{
		{time.Time{}, 4500},
		{at.Add(90 * time.Second), 4500},
		{at.Add(3 * time.Minute), 0},
	} {
		if n, err := s.ThreadTokens(ctx, thread, tt.since); err != nil || n != tt.want {
			t.Errorf("ThreadTokens(since %v) = %d, %v, want %d", tt.since, n, err, tt.want)
		}
	}
	tokens, eur, err := s.ThreadTotals(ctx, thread)
	if err != nil || tokens != 9000 || eur < 0.0309 || eur > 0.0311 {
		t.Errorf("ThreadTotals = %d, %v, %v, want 9000 tokens and €0.031", tokens, eur, err)
	}
}

// The naming call's title lands only while the thread's title is still the head its first
// message wrote. A human's rename in between wins, the model names a thread once, and the fixed
// titles of the inbox and a card thread never take a model's.
func TestTheModelsTitleLandsOnlyOverTheFirstMessagesHead(t *testing.T) {
	s := pgStore(t, "chat_model_title", "")
	if _, err := s.DB().Exec(`TRUNCATE chat_messages, chat_conversations, chat_seen, tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	repo, login, first := "sf/code", "sebastian", "Kannst du den Cache-Bug in main finden?"
	if _, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "user", Content: first}); err != nil {
		t.Fatal(err)
	}
	derived := factoryd.ThreadTitle(first)
	th, ok, err := s.Conversation(ctx, repo, login, 1)
	if err != nil || !ok || th.Title != derived || th.TaskID != "" {
		t.Fatalf("thread 1 = %+v, %v, %v, want the first message's head %q", th, ok, err, derived)
	}
	if ok, err := s.ModelTitle(ctx, repo, login, 1, "Cache-Bug in main", derived); err != nil || !ok {
		t.Fatalf("ModelTitle = %t, %v, want it to land", ok, err)
	}
	if th, _, _ := s.Conversation(ctx, repo, login, 1); th.Title != "Cache-Bug in main" {
		t.Fatalf("thread 1's title = %q, want the model's", th.Title)
	}
	// once is once: the head no longer matches, a second call writes not
	if ok, err := s.ModelTitle(ctx, repo, login, 1, "Another name", derived); err != nil || ok {
		t.Fatalf("the second ModelTitle = %t, %v, want refused", ok, err)
	}
	// a member's rename wins the same way
	if ok, err := s.RenameConversation(ctx, repo, login, 1, "Mine"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.ModelTitle(ctx, repo, login, 1, "Another name", derived); err != nil || ok {
		t.Fatalf("ModelTitle over a rename = %t, %v, want refused", ok, err)
	}
	if th, _, _ := s.Conversation(ctx, repo, login, 1); th.Title != "Mine" {
		t.Fatalf("thread 1's title = %q, want the member's", th.Title)
	}
	// the card thread's "#task" and the inbox's title do not match a head
	if n, err := s.EnsureCardThread(ctx, repo, login, "t-card"); err != nil || n != 2 {
		t.Fatalf("EnsureCardThread = %d, %v, want thread 2", n, err)
	}
	if ok, err := s.ModelTitle(ctx, repo, login, 2, "A card thread's name", factoryd.ThreadTitle("What is stuck on this card?")); err != nil || ok {
		t.Fatalf("ModelTitle on the card thread = %t, %v, want refused", ok, err)
	}
	if th, _, _ := s.Conversation(ctx, repo, login, 2); th.Title != "#t-card" || th.TaskID != "t-card" {
		t.Fatalf("the card thread = %+v, want its #task title kept", th)
	}
	n, err := s.EnsureInbox(ctx, repo, login)
	if err != nil || n != 3 {
		t.Fatalf("EnsureInbox = %d, %v, want thread 3", n, err)
	}
	if ok, err := s.ModelTitle(ctx, repo, login, n, "The inbox's name", factoryd.InboxTitle); err != nil || ok {
		t.Fatalf("ModelTitle on the inbox = %t, %v, want refused even on a matching head", ok, err)
	}
	if th, _, _ := s.Conversation(ctx, repo, login, n); th.Title != factoryd.InboxTitle {
		t.Fatalf("the inbox's title = %q, want %q", th.Title, factoryd.InboxTitle)
	}
}

// Clear old reads as read: a row up to the clear marker is no unread turn, whatever the seen
// marker says, a notice after the sweep counts until read, and the record keeps every row.
func TestClearedRowsReadAsSeen(t *testing.T) {
	s := chatStoreOf(t, "chat_threads")
	ctx := t.Context()
	repo, login := "sf/code", "anna"
	inbox, err := s.EnsureInbox(ctx, repo, login)
	if err != nil {
		t.Fatal(err)
	}
	notice := func(text string) int64 {
		t.Helper()
		id, err := s.AddChatMessage(ctx, repo, login, factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: text, Conversation: inbox})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	state := func() []int64 {
		t.Helper()
		th, ok, err := s.Conversation(ctx, repo, login, inbox)
		if err != nil || !ok {
			t.Fatalf("the inbox = %v, %v", ok, err)
		}
		return []int64{th.Unread, th.SeenUpto, th.ClearedUpto}
	}
	notice("#1 merged.")
	if err := s.MarkSeen(ctx, repo, login, inbox); err != nil {
		t.Fatal(err)
	}
	notice("#2 merged.")
	third := notice("#3 merged.")
	if err := s.MarkCleared(ctx, repo, login, inbox); err != nil {
		t.Fatal(err)
	}
	if got, want := state(), []int64{0, third, third}; !slices.Equal(got, want) {
		t.Errorf("unread, seen and cleared after the sweep = %v, want %v", got, want)
	}
	notice("#4 merged.")
	if got, want := state(), []int64{1, third, third}; !slices.Equal(got, want) {
		t.Errorf("unread, seen and cleared after a notice past the sweep = %v, want %v", got, want)
	}
	if err := s.MarkSeen(ctx, repo, login, inbox); err != nil {
		t.Fatal(err)
	}
	if got := state()[0]; got != 0 {
		t.Errorf("unread after the read = %d, want 0", got)
	}
	msgs, err := s.ChatMessages(ctx, repo, login, inbox, 10)
	if err != nil || len(msgs) != 4 {
		t.Fatalf("the stored inbox = %d rows, %v, want all 4", len(msgs), err)
	}
}

// The rows before a view's window that may still ask the human: an open ask, an escalation about a
// card, a question's poke, a poke with choices no press followed. A closed ask, a pressed
// poke, an inform, an escalation about no card and another thread's ask stay out.
func TestRequestsBeforeAWindowAreTheRowsThatMayStillAsk(t *testing.T) {
	s := chatStoreOf(t, "chat_threads")
	ctx := t.Context()
	repo, login := "sf/code", "anna"
	add := func(m factoryd.ChatMessage) int64 {
		t.Helper()
		if m.Conversation == 0 {
			m.Conversation = 1
		}
		id, err := s.AddChatMessage(ctx, repo, login, m)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "Old?", Choices: []string{"Yes", "No"}})
	add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: "#1 failed.", TaskID: "t-1", Choices: []string{"Try again", "Not now"}})
	add(factoryd.ChatMessage{Role: "user", Content: "Yes"})
	ask := add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "Night or hour?", Choices: []string{"Night", "Hour"}})
	esc := add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageEscalation, Content: "#2 needs you.", TaskID: "t-2", Choices: []string{"Yes", "No"}})
	add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageEscalation, Content: "Unbound."})
	add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: "#3 merged.", TaskID: "t-3"})
	choice := add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: "#4 failed.", TaskID: "t-4", Choices: []string{"Try again", "Not now"}})
	question := add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: "#5 asks: which port?", TaskID: "t-5", BirthKind: factoryd.EventQuestionAsked})
	add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "Elsewhere?", Choices: []string{"Yes"}, Conversation: 2})
	before := add(factoryd.ChatMessage{Role: "assistant", Content: "The window starts here."})
	add(factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageEscalation, Content: "#6 needs you.", TaskID: "t-6"})
	rows, err := s.ChatRequestsBefore(ctx, repo, login, 1, before)
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for _, m := range rows {
		got = append(got, m.ID)
	}
	if want := []int64{ask, esc, choice, question}; !slices.Equal(got, want) {
		t.Errorf("the requests before the window = %v, want %v", got, want)
	}
	if len(rows) > 0 && !slices.Equal(rows[0].Choices, []string{"Night", "Hour"}) {
		t.Errorf("the open ask's choices = %v, want its buttons", rows[0].Choices)
	}
}

// A press answers its own row alone, typed words every row before them: the ask's press closes the
// ask and leaves the poke before it open, the poke's own press closes the poke, and typed words
// close a later ask and poke both. ChatRequestsBefore and ChatAsks read the same rule.
func TestAPressAnswersItsOwnRowAndTypedWordsEveryRowBefore(t *testing.T) {
	s := chatStoreOf(t, "chat_threads")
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
