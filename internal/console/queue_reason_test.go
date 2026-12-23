package console_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
)

// A card's refusal keeps the time of its first refusal until the reason
// changes for real, and once the card is admitted no refusal re-stamps:
// the board's age tells the human how long the card has really waited.
func TestACardsRefusalKeepsItsFirstTime(t *testing.T) {
	ctx := context.Background()
	pg := &messenger.Store{PGStore: factorydtest.Store(t, "console")}
	if err := pg.CreateTask(ctx, kernel.Task{ID: "t-q", Repository: "linkshort/linkshort", Kind: "agent", Track: "direct", Status: "queued", Objective: "b", IssueNumber: 3}); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	text := func(at *time.Time) string {
		if at == nil {
			return "none"
		}
		return at.UTC().Format(time.RFC3339)
	}
	read := func(step, reason string, since *time.Time) {
		t.Helper()
		q, _, err := pg.Task(ctx, "t-q")
		if err != nil || q.QueueReason != reason || text(q.QueueSince) != text(since) {
			t.Fatalf("%s: Task = %q since %s (err %v), want %q since %s", step, q.QueueReason, text(q.QueueSince), err, reason, text(since))
		}
		board, err := pg.BoardTasks(ctx, "linkshort/linkshort")
		if err != nil || len(board) != 1 || board[0].QueueReason != reason || text(board[0].QueueSince) != text(since) {
			t.Fatalf("%s: BoardTasks = %+v (err %v), want %q since %s", step, board, err, reason, text(since))
		}
	}
	set := func(reason string, after time.Duration) {
		t.Helper()
		if err := pg.SetQueueReason(ctx, "t-q", reason, t0.Add(after)); err != nil {
			t.Fatalf("SetQueueReason(%q): %v", reason, err)
		}
	}
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }

	read("a new card", "", nil)
	set("waits on #7", 0)
	read("the first refusal", "waits on #7", at(0))
	set("waits on #7", time.Hour)
	read("the same reason again", "waits on #7", at(0))
	set("work bound 2 of 2", 2*time.Hour)
	read("a new reason", "work bound 2 of 2", at(2*time.Hour))
	set("work bound 3 of 2", 2*time.Hour+30*time.Minute)
	read("the count's reason at new numbers", "work bound 3 of 2", at(2*time.Hour))
	wait := func(step, want string) {
		t.Helper()
		board, err := pg.BoardTasks(ctx, "linkshort/linkshort")
		if err != nil || len(board) != 1 || board[0].SlotWait != want {
			t.Fatalf("%s: BoardTasks = %+v (err %v), want the wait %q", step, board, err, want)
		}
	}
	wait("the count holds the card", "waits for its turn to start, 0 ahead (0 running)")
	set("work bound 0 of 0 on the nodes", 3*time.Hour)
	read("the nodes' reason is the count's kind", "work bound 0 of 0 on the nodes", at(2*time.Hour))
	wait("the nodes hold the card", "waits for room on the nodes, 0 ahead (0 running)")
	set("work bound 0 of 100, 2 CI jobs first", 3*time.Hour)
	wait("CI jobs hold the card", "waits for 2 CI jobs to start first (0 running)")
	set("work bound 0 of 100, 1 CI jobs first", 3*time.Hour)
	wait("a CI job holds the card", "waits for 1 CI job to start first (0 running)")
	set("work bound 0 of 100, #16 first", 3*time.Hour)
	wait("a card of its project holds the card", "waits for its turn to start, 0 ahead (0 running)")
	set("work bound 0 of 100, whiteboard/whiteboard#16 first", 3*time.Hour)
	wait("a card of another project holds the card", "waits for whiteboard/whiteboard#16 to start first (0 running)")
	set("no issue", 4*time.Hour)
	read("a plain reason after the count's", "no issue", at(4*time.Hour))
	if err := pg.SetAdmitted(ctx, "t-q"); err != nil {
		t.Fatal(err)
	}
	read("the admission's stamp", "", nil)
	set("work bound 2 of 2", 6*time.Hour)
	read("a refusal read before the card's admission", "", nil)
}

// The board counts the cards ahead of a card that waits for a slot in the
// queue's line, by when each began to wait: t-old, filed first, waits since
// 10:00, and t-new, filed after it, since 09:00, so t-new is first.
func TestTheBoardCountsTheCardsAheadByWhenEachBeganToWait(t *testing.T) {
	ctx := context.Background()
	pg := &messenger.Store{PGStore: factorydtest.Store(t, "console")}
	t0 := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	for i, c := range []struct {
		id    string
		since time.Duration
	}{{"t-old", time.Hour}, {"t-new", 0}} {
		if err := pg.CreateTask(ctx, kernel.Task{ID: c.id, Repository: "linkshort/linkshort", Kind: "agent", Track: "direct", Status: "queued", Objective: "b", IssueNumber: int64(3 + i),
			CreatedAt: t0.Add(-time.Hour + time.Duration(i)*time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := pg.SetQueueReason(ctx, c.id, "work bound 1 of 1", t0.Add(c.since)); err != nil {
			t.Fatal(err)
		}
	}
	board, err := pg.BoardTasks(ctx, "linkshort/linkshort")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"t-new": "waits for its turn to start, 0 ahead (0 running)", "t-old": "waits for its turn to start, 1 ahead (0 running)"}
	for _, b := range board {
		if b.SlotWait != want[b.ID] {
			t.Errorf("%s: wait %q, want %q", b.ID, b.SlotWait, want[b.ID])
		}
	}
	if len(board) != 2 {
		t.Fatalf("board %+v, want both cards", board)
	}
}
