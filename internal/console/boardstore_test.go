package console_test

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

func boardStore(t *testing.T) *messenger.Store {
	t.Helper()
	return &messenger.Store{PGStore: factorydtest.Store(t, "console")}
}

func boardIDs(tasks []cardfaces.BoardTask) []string {
	var out []string
	for _, tk := range tasks {
		out = append(out, tk.ID)
	}
	return out
}

func finish(t *testing.T, pg *messenger.Store, interval, ids string) {
	t.Helper()
	if _, err := pg.DB().Exec(`UPDATE tasks SET finished_at = now() - interval '` + interval + `' WHERE id IN (` + ids + `)`); err != nil {
		t.Fatal(err)
	}
}

func make1(t *testing.T, pg *messenger.Store, tasks ...kernel.Task) {
	t.Helper()
	for _, tk := range tasks {
		tk.BudgetEUR, tk.Repository, tk.Kind = 1, cmp.Or(tk.Repository, "sf/r"), cmp.Or(tk.Kind, "agent")
		if tk.Kind == "agent" {
			tk.Track = "direct"
		}
		if err := pg.CreateTask(context.Background(), tk); err != nil {
			t.Fatalf("CreateTask %s: %v", tk.ID, err)
		}
	}
}

// A project's board holds its own open cards, most urgent first, each
// naming the other project's card it waits on, and never a finished card, a
// chat or another project's card.
func TestTheBoardHoldsOneProjectsOpenCardsMostUrgentFirst(t *testing.T) {
	ctx := context.Background()
	pg := boardStore(t)
	make1(t, pg,
		kernel.Task{ID: "low", Status: "queued"},
		kernel.Task{ID: "waits", Priority: 1, Status: "waiting-deps", IssueNumber: 4},
		kernel.Task{ID: "high", Priority: 3, Status: "running"},
		kernel.Task{ID: "done", Priority: 5, Status: "done"},
		kernel.Task{ID: "chat", Priority: 5, Status: "running", Kind: kernel.KindChat},
		kernel.Task{ID: "theirs", Priority: 5, Status: "queued", IssueNumber: 9, Repository: "sf/other"})
	if err := pg.AddTaskDeps(ctx, "waits", []string{"theirs"}); err != nil {
		t.Fatal(err)
	}
	got, err := pg.BoardTasks(ctx, "sf/r")
	if err != nil || !slices.Equal(boardIDs(got), []string{"high", "waits", "low"}) {
		t.Fatalf("BoardTasks = %v, %v; want high, waits, low", boardIDs(got), err)
	}
	if got[1].WaitingOn != "#9" {
		t.Fatalf("the waiting card reads %q, want the other project's #9", got[1].WaitingOn)
	}
}

// Done holds the ended cards of the agents and of the human lane, newest
// first whatever their rank, within the window and without chats. Pages go on
// where the last ended: ties by id, no card repeated or dropped, and a card
// that finishes meanwhile shows on a first page only.
func TestTheDoneColumnIsNewestFirstAndPagesDropAndRepeatNoCard(t *testing.T) {
	ctx := context.Background()
	pg := boardStore(t)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	minute := func(n int) time.Time { return base.Add(time.Duration(-n) * time.Minute) }
	cards := []struct {
		kernel.Task
		at *time.Time
	}{
		{kernel.Task{ID: "a", Status: "done"}, ptr(minute(0))},
		{kernel.Task{ID: "b", Status: "failed"}, ptr(minute(1))},
		{kernel.Task{ID: "c", Status: "done"}, ptr(minute(1))},
		{kernel.Task{ID: "d", Status: "closed"}, ptr(minute(1))},
		{kernel.Task{ID: "e", Priority: 9, Status: "done"}, ptr(minute(2))},
		{kernel.Task{ID: "g", Status: "done"}, ptr(base.AddDate(0, 0, -8))},
		{kernel.Task{ID: "h", Status: "done", Kind: "human"}, ptr(minute(0))},
		{kernel.Task{ID: "i", Status: "closed", Kind: kernel.KindChat}, ptr(minute(0))},
		{kernel.Task{ID: "j", Status: "done", Repository: "sf/other"}, ptr(minute(0))},
		{kernel.Task{ID: "k", Status: "running"}, nil},
	}
	for _, c := range cards {
		make1(t, pg, c.Task)
		if _, err := pg.DB().Exec(`UPDATE tasks SET finished_at = $2 WHERE id = $1`, c.ID, c.at); err != nil {
			t.Fatal(err)
		}
	}
	page := func(q factoryd.FinishedQuery, want ...string) []cardfaces.BoardTask {
		t.Helper()
		q.Repository, q.Since, q.Statuses = "sf/r", base.AddDate(0, 0, -7), cases.FinalStatuses
		got, _, err := pg.FinishedTasks(ctx, q)
		if err != nil || !slices.Equal(boardIDs(got), want) {
			t.Fatalf("FinishedTasks(%+v) = %v, %v; want %v", q, boardIDs(got), err, want)
		}
		return got
	}
	page(factoryd.FinishedQuery{}, "a", "h", "b", "c", "d", "e")
	first := page(factoryd.FinishedQuery{Limit: 2}, "a", "h")
	second := page(factoryd.FinishedQuery{Limit: 2, After: factoryd.CursorOf(first[1].Task)}, "b", "c")
	if _, err := pg.DB().Exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 'k'`); err != nil {
		t.Fatal(err)
	}
	page(factoryd.FinishedQuery{Limit: 2, After: factoryd.CursorOf(second[1].Task)}, "d", "e")
	page(factoryd.FinishedQuery{Limit: 2}, "k", "a")
}

func ptr[T any](v T) *T { return &v }

// The go action's hand-over is claimed once per card: of two racing hands the
// second is refused, and a failed filing's release lets the next claim again.
func TestAHandOverIsClaimedOncePerCard(t *testing.T) {
	ctx := context.Background()
	pg := boardStore(t)
	make1(t, pg, kernel.Task{ID: "t-go", Kind: "human", Status: "waiting-human"})
	claim := func() int64 {
		id, err := pg.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: "t-go", Kind: factoryd.IntakeHandover, Author: "sebastian", Body: "handed to the factory"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	if first, second := claim(), claim(); first == 0 || second != 0 {
		t.Fatalf("claims = %d, %d; want the first to hold the card and the racing one refused", first, second)
	}
	if err := pg.ReleaseHandover(ctx, "t-go"); err != nil {
		t.Fatal(err)
	}
	if again := claim(); again == 0 {
		t.Fatal("the claim after the release was refused")
	}
}

// A merged card waits on the board, with its run's word, until the chain's
// run settles green; a done card stays on the board while its pull request's
// run has not gone green and is done once it has.
func TestAMergedCardWaitsOnTheBoardForItsChainRun(t *testing.T) {
	ctx := context.Background()
	pg := boardStore(t)
	make1(t, pg,
		kernel.Task{ID: "t-era", Status: "done", PRNumber: 11},
		kernel.Task{ID: "t-green", Status: "done", PRNumber: 12},
		kernel.Task{ID: "t-run", Status: "merged", PRNumber: 13},
		kernel.Task{ID: "t-red", Status: "merged", PRNumber: 14})
	finish(t, pg, "90 minutes", "'t-era'")
	finish(t, pg, "20 minutes", "'t-green'")
	for _, row := range []struct {
		pr, run int64
		sha, st string
	}{{0, 50, "e0", "success"}, {12, 51, "e1", "success"}, {13, 52, "e2", "running"}, {14, 53, "e3", "failure"}} {
		if err := pg.RecordChainRun(ctx, "sf/r", row.pr, row.sha, row.run, 0, row.st); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pg.DB().Exec(`UPDATE chain_runs SET updated_at = now() - interval '80 minutes' WHERE run_id = 50`); err != nil {
		t.Fatal(err)
	}
	board, err := pg.BoardTasks(ctx, "sf/r")
	if err != nil || !slices.Equal(boardIDs(board), []string{"t-red", "t-run"}) || board[0].ChainState != "failure" || board[1].ChainState != "running" {
		t.Fatalf("BoardTasks = %+v, %v; want the merged cards with their runs' words", board, err)
	}
	done, _, err := pg.FinishedTasks(ctx, factoryd.FinishedQuery{Repository: "sf/r", Statuses: cases.FinalStatuses, Since: time.Now().Add(-7 * 24 * time.Hour)})
	if err != nil || !slices.Equal(boardIDs(done), []string{"t-green", "t-era"}) {
		t.Fatalf("FinishedTasks = %v, %v; want the card of the green run and the one before the chain", boardIDs(done), err)
	}
}

// A conversation's messages are read forward from the last one seen, within
// that conversation alone, as many as the limit allows.
func TestAConversationsMessagesPageForwardFromTheLastSeen(t *testing.T) {
	ctx := context.Background()
	pg := boardStore(t)
	var ids []int64
	for i := range 5 {
		id, err := pg.AddChatMessage(ctx, "acme/app", "sebastian", messenger.ChatMessage{Role: "user", Content: fmt.Sprint("m", i), Conversation: 2})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := pg.AddChatMessage(ctx, "acme/app", "sebastian", messenger.ChatMessage{Role: "user", Content: "elsewhere", Conversation: 3}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		after int64
		want  []string
	}{{ids[0], []string{"m1", "m2"}}, {ids[2], []string{"m3", "m4"}}, {ids[4], nil}} {
		rows, err := pg.ChatMessagesAfter(ctx, "acme/app", "sebastian", 2, c.after, 2)
		var got []string
		for _, m := range rows {
			got = append(got, m.Content)
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Fatalf("after %d: %q, %v; want %q", c.after, got, err, c.want)
		}
	}
}
