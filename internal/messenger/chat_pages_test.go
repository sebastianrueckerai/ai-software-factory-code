package messenger_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A reader behind by more than a page reads forward from the last id it holds: the rows come
// oldest first, at most limit, and a row's cards and moments come back as stored.
func TestAReaderPagesForwardAndRowsKeepCardsAndMoments(t *testing.T) {
	s := chatStoreOf(t, "chat")
	ctx := context.Background()
	moment := kernel.Moment{At: time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC), Layout: kernel.LayoutClock}
	var ids []int64
	for i, text := range []string{"one", "two", "three"} {
		m := factoryd.ChatMessage{Role: "user", Content: text, Conversation: 1}
		if i == 1 {
			m.Cards = []string{"t-1", "t-2"}
			m.Moments = kernel.Moments{moment}
		}
		id, err := s.AddChatMessage(ctx, "sf/code", "anna", m)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	page, err := s.ChatMessagesAfter(ctx, "sf/code", "anna", 1, ids[0], 1)
	if err != nil || len(page) != 1 || page[0].Content != "two" {
		t.Fatalf("one row after the first = %+v, %v, want two", page, err)
	}
	if !slices.Equal(page[0].Cards, []string{"t-1", "t-2"}) || len(page[0].Moments) != 1 || !page[0].Moments[0].At.Equal(moment.At) || page[0].Moments[0].Layout != moment.Layout {
		t.Fatalf("row two cards %v moments %v, want t-1 t-2 and the stored moment", page[0].Cards, page[0].Moments)
	}
	rest, err := s.ChatMessagesAfter(ctx, "sf/code", "anna", 1, ids[0], 10)
	if err != nil || len(rest) != 2 || rest[0].Content != "two" || rest[1].Content != "three" {
		t.Fatalf("every row after the first = %+v, %v, want two, three", rest, err)
	}
	if none, err := s.ChatMessagesAfter(ctx, "sf/code", "anna", 1, ids[2], 10); err != nil || len(none) != 0 {
		t.Fatalf("after the last row = %+v, %v, want none", none, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.ChatMessagesAfter(cancelled, "sf/code", "anna", 1, 0, 10); err == nil {
		t.Fatal("a read on a cancelled context answered no error")
	}
}
