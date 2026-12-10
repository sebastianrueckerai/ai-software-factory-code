package factoryd

import (
	"context"
	"slices"
	"testing"
	"time"
)

func chatStore(t *testing.T) *PGStore {
	t.Helper()
	s := pgStore(t, "factoryd_chat", "")
	s.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	if _, err := s.db.ExecContext(t.Context(), `TRUNCATE tasks, chat_messages, chat_attachments, chat_conversations, chat_proposals, chat_seen, ledger, events, audit, cap_resets CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s
}

// withConversation is m in thread n.
func withConversation(m ChatMessage, n int64) ChatMessage {
	m.Conversation = n
	return m
}

// A card's history is its own events, newest first, at most limit.
func TestPGStoreTaskEvents(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	var ids []int64
	for _, e := range []Event{
		{Repository: "sf/r", TaskID: "t-1", Kind: EventCardFiled, Actor: "a", Via: ViaButton},
		{Repository: "sf/r", TaskID: "t-2", Kind: EventCardRetried, Actor: "a", Via: ViaButton},
		{Repository: "sf/r", TaskID: "t-1", Kind: EventCardEdited, Actor: "b", Via: ViaChat},
		{Repository: "sf/r", TaskID: "t-1", Kind: EventAccentSet, Actor: "b", Via: ViaChat},
	} {
		id, err := s.Record(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	got, err := s.TaskEvents(ctx, "t-1", 2)
	if err != nil {
		t.Fatal(err)
	}
	var gotIDs []int64
	for _, e := range got {
		gotIDs = append(gotIDs, e.ID)
	}
	if !slices.Equal(gotIDs, []int64{ids[3], ids[2]}) || got[0].Kind != EventAccentSet || got[0].Via != ViaChat {
		t.Fatalf("TaskEvents(t-1, 2) = %+v, want ids %d, %d", got, ids[3], ids[2])
	}
}

func TestPGStoreLiveSessionKeepsItsSpendBaseline(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	task, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	base := 3.54
	for name, want := range map[string]*float64{"known": &base, "unread": nil} {
		l := LiveSession{TaskID: task.ID, SessionID: "s1", Namespace: "ns", Pod: "p", MessageToken: "tok", StartedAt: time.Now(), Deadline: time.Now(), SpentAtStart: want, Owner: "o1", Activity: "run-1/7"}
		if err := s.PutLiveSession(ctx, l); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.LiveSession(ctx, task.ID)
		if err != nil || !ok || got.Owner != "o1" || got.Activity != "run-1/7" || (want == nil) != (got.SpentAtStart == nil) || (want != nil && *got.SpentAtStart != *want) {
			t.Fatalf("%s: read back %+v, %v, %v; want baseline %v", name, got, ok, err, want)
		}
	}
}

// The live row keeps the agent time added and the budget the session took, and a row written
// without them reads none. A raise moves the deadline and both for the row's owner alone, and a
// reattach resumes the log where it was.
func TestPGStoreLiveSessionDeadlineMovesAlone(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	task, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	row := LiveSession{TaskID: task.ID, SessionID: "s1", Namespace: "ns", Pod: "p", MessageToken: "tok", StartedAt: deadline.Add(-time.Hour), Deadline: deadline, Owner: "a"}
	if err := s.PutLiveSession(ctx, row); err != nil {
		t.Fatal(err)
	}
	if l, _, err := s.LiveSession(ctx, task.ID); err != nil || l.TimeAdded != nil || l.BudgetEUR != nil {
		t.Fatalf("live row %+v, %v; want no time added and no budget on a row written without them", l, err)
	}
	added, budget := 10*time.Minute, 5.0
	row.TimeAdded, row.BudgetEUR = &added, &budget
	if err := s.PutLiveSession(ctx, row); err != nil {
		t.Fatal(err)
	}
	if l, _, err := s.LiveSession(ctx, task.ID); err != nil || l.TimeAdded == nil || *l.TimeAdded != 10*time.Minute || l.BudgetEUR == nil || *l.BudgetEUR != 5 {
		t.Fatalf("live row %+v, %v; want 10 minutes added and a budget of 5.00", l, err)
	}
	if err := s.SetLiveSessionLines(ctx, task.ID, 40); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLiveSessionDeadline(ctx, task.ID, "b", deadline.Add(time.Hour), time.Hour, 9); err != nil {
		t.Fatal(err)
	}
	if l, _, err := s.LiveSession(ctx, task.ID); err != nil || !l.Deadline.Equal(deadline) || *l.TimeAdded != 10*time.Minute || *l.BudgetEUR != 5 {
		t.Fatalf("live row %+v, %v; want a stranger's write to change nothing", l, err)
	}
	if err := s.SetLiveSessionDeadline(ctx, task.ID, "a", deadline.Add(24*time.Minute), 34*time.Minute, 6.5); err != nil {
		t.Fatal(err)
	}
	if l, _, err := s.LiveSession(ctx, task.ID); err != nil || !l.Deadline.Equal(deadline.Add(24*time.Minute)) || *l.TimeAdded != 34*time.Minute || *l.BudgetEUR != 6.5 ||
		l.Lines != 40 || l.Owner != "a" {
		t.Fatalf("live row %+v, %v; want the deadline 24 minutes later with 34 minutes added and 6.50 EUR, 40 lines and owner a", l, err)
	}
}

// The row's owner is the claim: a take succeeds only from the owner it
// names, and a release deletes the row only for its owner, so an attempt
// that lost the row deletes nothing.
func TestPGStoreLiveSessionOwnerIsACompareAndSet(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	task, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutLiveSession(ctx, LiveSession{TaskID: task.ID, SessionID: "s1", Namespace: "ns", Pod: "p", MessageToken: "tok", StartedAt: time.Now(), Deadline: time.Now(), Owner: "a"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.TakeLiveSession(ctx, task.ID, "stale", "b"); err != nil || ok {
		t.Fatalf("take from a stranger = %v, %v, want refused", ok, err)
	}
	if ok, err := s.TakeLiveSession(ctx, task.ID, "a", "b"); err != nil || !ok {
		t.Fatalf("take from the owner = %v, %v, want taken", ok, err)
	}
	if l, _, _ := s.LiveSession(ctx, task.ID); l.Owner != "b" {
		t.Fatalf("owner = %q, want b", l.Owner)
	}
	// holds(): the owner's take of its own row changes nothing and answers held
	if ok, err := s.TakeLiveSession(ctx, task.ID, "b", "b"); err != nil || !ok {
		t.Fatalf("the owner's own take = %v, %v, want held", ok, err)
	}
	if ok, err := s.ReleaseLiveSession(ctx, task.ID, "a"); err != nil || ok {
		t.Fatalf("release by the old owner = %v, %v, want no row deleted", ok, err)
	}
	if _, ok, _ := s.LiveSession(ctx, task.ID); !ok {
		t.Fatal("the old owner's release deleted the new owner's row")
	}
	if ok, err := s.ReleaseLiveSession(ctx, task.ID, "b"); err != nil || !ok {
		t.Fatalf("release by the owner = %v, %v, want the row deleted", ok, err)
	}
	if ok, err := s.ReleaseLiveSession(ctx, task.ID, "b"); err != nil || ok {
		t.Fatalf("second release = %v, %v, want no row", ok, err)
	}
}
