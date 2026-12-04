package pg

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// pgStores are the stores whose queue reason and slot count must agree:
// Postgres; the fake runs in internal/factoryd.
var pgStores = map[string]func(*testing.T) Store{
	"postgres": func(t *testing.T) Store {
		s, err := OpenStore(context.Background(), schematest.DSN(t, "queue_reason"))
		if err != nil {
			t.Fatalf("OpenStore: %v", err)
		}
		t.Cleanup(func() { s.PgDB().Close() })
		if _, err := s.PgDB().ExecContext(context.Background(), `TRUNCATE tasks CASCADE`); err != nil {
			t.Fatalf("truncate: %v", err)
		}
		return s
	},
}

// A refusal that repeats the stored reason keeps the time of the first, as
// does the count's at new numbers, a new reason restarts it. The
// admission's stamp clears both too, and an admitted card takes no reason,
// though a refusal read before its admission writes one. The board's read
// carries what the card's read does.
func TestSetQueueReasonKeepsTheFirstRefusalTime(t *testing.T) {
	for name, open := range pgStores {
		t.Run(name, func(t *testing.T) {
			ctx, s := context.Background(), open(t)
			if err := s.CreateTask(ctx, Task{ID: "t-q", Repository: "sf/r", Kind: "agent", Track: "direct", Status: "queued", Objective: "b", IssueNumber: 3}); err != nil {
				t.Fatal(err)
			}
			t0 := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
			text := func(at *time.Time) string {
				if at == nil {
					return "none"
				}
				return at.UTC().Format(time.RFC3339)
			}
			read := func(step string, reason string, since *time.Time) {
				t.Helper()
				q, _, err := s.Task(ctx, "t-q")
				if err != nil || q.QueueReason != reason || text(q.QueueSince) != text(since) {
					t.Fatalf("%s: Task = %q since %s (err %v), want %q since %s", step, q.QueueReason, text(q.QueueSince), err, reason, text(since))
				}
				board, err := s.BoardTasks(ctx, "sf/r")
				if err != nil || len(board) != 1 || board[0].QueueReason != reason || text(board[0].QueueSince) != text(since) {
					t.Fatalf("%s: BoardTasks = %+v (err %v), want %q since %s", step, board, err, reason, text(since))
				}
			}
			set := func(reason string, after time.Duration) {
				t.Helper()
				if err := s.SetQueueReason(ctx, "t-q", reason, t0.Add(after)); err != nil {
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
			set("no issue", 4*time.Hour)
			read("a plain reason after the count's", "no issue", at(4*time.Hour))
			if err := s.SetAdmitted(ctx, "t-q"); err != nil {
				t.Fatal(err)
			}
			read("the admission's stamp", "", nil)
			set("work bound 2 of 2", 6*time.Hour)
			read("a refusal read before the card's admission", "", nil)
		})
	}
}

// A node wait line shows on a running card and clears; a card that is not
// running takes none, and a clear leaves another kind of reason alone.
func TestSetNodeWaitShowsOnARunningCardOnly(t *testing.T) {
	for name, open := range pgStores {
		t.Run(name, func(t *testing.T) {
			ctx, s := context.Background(), open(t)
			for id, status := range map[string]string{"t-run": "running", "t-q": "queued"} {
				if err := s.CreateTask(ctx, Task{ID: id, Repository: "sf/r", Kind: "agent", Track: "direct", Status: status, Objective: "b", IssueNumber: int64(len(id))}); err != nil {
					t.Fatal(err)
				}
			}
			reason := func(id string) string {
				t.Helper()
				task, _, err := s.Task(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return task.QueueReason
			}
			line := NodeWaitReason + "no node has 4Gi of memory free"
			for _, id := range []string{"t-run", "t-q"} {
				if err := s.SetNodeWait(ctx, id, line); err != nil {
					t.Fatal(err)
				}
			}
			if got := reason("t-run"); got != line {
				t.Fatalf("running card's reason = %q, want %q", got, line)
			}
			if got := reason("t-q"); got != "" {
				t.Fatalf("queued card's reason = %q, want none", got)
			}
			if err := s.SetNodeWait(ctx, "t-run", ""); err != nil {
				t.Fatal(err)
			}
			if got := reason("t-run"); got != "" {
				t.Fatalf("running card's reason after the clear = %q, want none", got)
			}
			if err := s.SetQueueReason(ctx, "t-q", "work bound 3 of 3", time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := s.SetNodeWait(ctx, "t-q", ""); err != nil {
				t.Fatal(err)
			}
			if got := reason("t-q"); got != "work bound 3 of 3" {
				t.Fatalf("the clear took another kind's reason: %q", got)
			}
		})
	}
}
