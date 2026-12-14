package messenger_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestAnOutboxRowJoinsItsLinkAndInboxRowAndKeepsItsTryBookkeeping(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "deliver", `TRUNCATE messenger_codes, messenger_links, notify_levels, notify_deliveries, chat_messages, chat_conversations CASCADE`)

	n, err := s.EnsureInbox(ctx, "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	row, err := s.AddChatMessage(ctx, "sf/code", "sebastian", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageEscalation,
		Content: "#13 needs you", TaskID: "t1", Conversation: n, BirthKind: kernel.EventQuestionAsked})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ConsumeMessengerCode(ctx, deliverCode(t, s, "sebastian"), factoryd.VenueTelegram, "4242", "7"); err != nil || !ok {
		t.Fatalf("the link for the outbox: %v %v", ok, err)
	}
	link := deliverLinks(t, s, "sebastian")[0].ID
	if err := s.QueueDelivery(ctx, row, link); err != nil {
		t.Fatalf("QueueDelivery: %v", err)
	}

	due, err := s.DeliveriesDue(ctx, 10)
	if err != nil || len(due) != 1 {
		t.Fatalf("DeliveriesDue = %+v, %v; want the one pending row", due, err)
	}
	d := due[0]
	if d.MessageID != row || d.LinkID != link || d.Venue != factoryd.VenueTelegram || d.Address != "4242" || d.Login != "sebastian" ||
		d.Repository != "sf/code" || d.Content != "#13 needs you" || d.Kind != factoryd.MessageEscalation ||
		d.BirthKind != kernel.EventQuestionAsked || d.TaskID != "t1" || d.Conversation != n || d.Tries != 0 {
		t.Fatalf("the due row = %+v", d)
	}

	// a failed try counts and waits: the row is not due until its next try
	if err := s.RetryDelivery(ctx, d.ID, 5*time.Minute, "429"); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.DeliveriesDue(ctx, 10); len(due) != 0 {
		t.Fatalf("a retried row is due: %+v", due)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE notify_deliveries SET next_try = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.DeliveriesDue(ctx, 10); len(due) != 1 || due[0].Tries != 1 || due[0].LastError != "429" {
		t.Fatalf("after the try = %+v, want one try and its error", due)
	}

	// a deferral waits without counting a try
	if err := s.DeferDelivery(ctx, d.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.DeliveriesDue(ctx, 10); len(due) != 0 {
		t.Fatalf("a deferred row is due: %+v", due)
	}
	var tries int
	if err := s.DB().QueryRowContext(ctx, `SELECT tries FROM notify_deliveries WHERE id = $1`, d.ID).Scan(&tries); err != nil || tries != 1 {
		t.Fatalf("tries after the deferral = %d, %v; want 1", tries, err)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE notify_deliveries SET next_try = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}

	// a sent row records the venue's id and lists until its settle edit lands
	if err := s.RecordDeliverySent(ctx, d.ID, "77"); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.DeliveriesDue(ctx, 10); len(due) != 0 {
		t.Fatalf("a sent row is due: %+v", due)
	}
	sent, err := s.DeliveriesSent(ctx, 7*24*time.Hour)
	if err != nil || len(sent) != 1 || sent[0].Ref != "77" || sent[0].ID != d.ID {
		t.Fatalf("DeliveriesSent = %+v, %v; want the row with ref 77", sent, err)
	}
	if sent, _ = s.DeliveriesSent(ctx, time.Nanosecond); len(sent) != 0 {
		t.Fatalf("a row sent before the window lists: %+v", sent)
	}
	if err := s.MarkDeliveryEdited(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if sent, _ = s.DeliveriesSent(ctx, 7*24*time.Hour); len(sent) != 0 {
		t.Fatalf("an edited row still lists: %+v", sent)
	}

	// a failed row and a dropped row never come due
	if err := s.FailDelivery(ctx, d.ID, "blocked"); err != nil {
		t.Fatal(err)
	}
	if err := s.QueueDelivery(ctx, row, link); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.DeliveriesDue(ctx, 10); len(due) != 1 || due[0].ID == d.ID {
		t.Fatalf("due after the second queue = %+v, want the new row alone", due)
	}
	if err := s.DropDelivery(ctx, due[0].ID); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.DeliveriesDue(ctx, 10); len(due) != 0 {
		t.Fatalf("the dropped row is due: %+v", due)
	}
}

func TestADueRowWaitsForItsInboxRowToLandAndTheLimitCapsThePass(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "deliver", `TRUNCATE messenger_codes, messenger_links, notify_deliveries, chat_messages, chat_conversations CASCADE`)
	n, err := s.EnsureInbox(ctx, "sf/code", "anna")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ConsumeMessengerCode(ctx, deliverCode(t, s, "anna"), factoryd.VenueTelegram, "1", "1"); err != nil || !ok {
		t.Fatalf("bind: %v %v", ok, err)
	}
	link := deliverLinks(t, s, "anna")[0].ID
	var ids []int64
	for _, c := range []string{"one", "two", "three"} {
		id, err := s.AddChatMessage(ctx, "sf/code", "anna", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: c, Conversation: n})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.QueueDelivery(ctx, id, link); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	due, err := s.DeliveriesDue(ctx, 2)
	if err != nil || len(due) != 2 || due[0].MessageID != ids[0] || due[1].MessageID != ids[1] {
		t.Fatalf("DeliveriesDue(2) = %+v, %v; want the two oldest rows in order", due, err)
	}
	// an inbox row still queued has not landed: its copy waits
	if _, err := s.DB().ExecContext(ctx, `UPDATE chat_messages SET queued = true WHERE id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	due, err = s.DeliveriesDue(ctx, 10)
	if err != nil || len(due) != 2 || due[0].MessageID != ids[1] || due[1].MessageID != ids[2] {
		t.Fatalf("DeliveriesDue with the first row queued = %+v, %v; want the other two", due, err)
	}
}
