package engine_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A final card moved back to queued is unfinished again: its finish and its spend
// settlement are cleared, so the settlement runs again at its next end. A merge still
// stamps its finish.
func TestAReopenedCardIsUnfinishedAgain(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.CreateTask(ctx, factoryd.Task{ID: "t-p", BudgetEUR: 1, Status: "done", Kind: "agent", Track: "direct", Repository: repo}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET settled_at = now() WHERE id = 't-p'`); err != nil {
		t.Fatal(err)
	}
	finish := func() (finished, settled bool) {
		t.Helper()
		if err := s.DB().QueryRowContext(ctx, `SELECT finished_at IS NOT NULL, settled_at IS NOT NULL FROM tasks WHERE id = 't-p'`).Scan(&finished, &settled); err != nil {
			t.Fatal(err)
		}
		return finished, settled
	}
	if f, st := finish(); !f || !st {
		t.Fatalf("the done card: finished %t, settled %t; want both", f, st)
	}
	if err := s.TransitionTask(ctx, "t-p", []string{"done"}, "queued"); err != nil {
		t.Fatal(err)
	}
	if f, st := finish(); f || st {
		t.Fatalf("the reopened card: finished %t, settled %t; want neither", f, st)
	}
	if err := s.MarkStarted(ctx, "t-p"); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionTask(ctx, "t-p", []string{"running"}, "merged"); err != nil {
		t.Fatal(err)
	}
	if f, st := finish(); !f || st {
		t.Fatalf("the merged card: finished %t, settled %t; want finished, not settled", f, st)
	}
}

// The spend of a card is the ledger's sum, never the booked spend plus the provider's
// figure: a settlement books only the difference, a difference below a nano-euro books
// nothing, the final settlement of a finished card books its negative difference on the
// card's own day and runs once, and a card the provider agrees with is settled with no row.
func TestASettlementSetsASpendToTheLedgerAndRunsOnce(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for _, tk := range []factoryd.Task{
		{ID: "pre-final", BudgetEUR: 2, SpentEUR: 0.5, Status: "done", Track: "direct"},
		{ID: "pre-window", BudgetEUR: 2, SpentEUR: 0.5, Status: "done", Track: "direct"},
		{ID: "same", BudgetEUR: 2, SpentEUR: 0.25, Status: "done", Track: "direct"},
		{ID: "s-cut", BudgetEUR: 2, SpentEUR: 0.4767, Status: "done", Track: "direct"},
		{ID: "s-tool", BudgetEUR: 2, SpentEUR: 1, Status: "done", Track: "direct"},
	} {
		tk.Repository, tk.Kind = repo, "agent"
		if err := s.CreateTask(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET finished_at = now() - interval '3 hours' WHERE id IN ('pre-final', 'pre-window', 'same', 's-cut');
		INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('same', 'model', 'small', 0.25), ('s-tool', 'model', 'small', 0.75), ('s-tool', 'tool', 'web_scrape', 0.25);
		INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ('s-cut', current_date - 1, 'model', 'small', 0.1873), ('s-cut', current_date - 1, 'model', 'review/big', 0.2894)`); err != nil {
		t.Fatal(err)
	}
	spent := func(id string) float64 {
		t.Helper()
		got, _, err := s.Task(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return got.SpentEUR
	}
	near := func(step string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("%s: spent %v, want %v", step, got, want)
		}
	}
	if changed, err := s.SettleSpendFinal(ctx, "pre-final", 0.5); err != nil || !changed {
		t.Fatalf("SettleSpendFinal(pre-final) = %v, %v; want it booked", changed, err)
	}
	near("a spend that predates the ledger, final", spent("pre-final"), 0.5)
	if changed, err := s.SettleSpend(ctx, "pre-window", 0.625); err != nil || !changed {
		t.Fatalf("SettleSpend(pre-window) = %v, %v", changed, err)
	}
	near("inside the window", spent("pre-window"), 0.625)
	if changed, err := s.SettleSpend(ctx, "pre-window", 0.625); err != nil || changed {
		t.Fatalf("the same figure again = %v, %v; want nothing booked", changed, err)
	}
	if changed, err := s.SettleSpendFinal(ctx, "same", 0.25); err != nil || changed {
		t.Fatalf("the provider's figure equal to the ledger = %v, %v; want unchanged", changed, err)
	}

	for _, step := range []struct{ reported, want float64 }{{1, 1.25}, {1.125, 1.375}, {0.9, 1.375}, {1.125 + 5e-10, 1.375}} {
		if _, err := s.SettleSpend(ctx, "s-tool", step.reported); err != nil {
			t.Fatal(err)
		}
		near("the provider's figure", spent("s-tool"), step.want)
	}
	var rows string
	if err := s.DB().QueryRowContext(ctx, `SELECT string_agg(eur::text, ' ' ORDER BY id) FROM ledger WHERE task_id = 's-tool' AND kind = 'settlement'`).Scan(&rows); err != nil || rows != "0.25 0.125" {
		t.Fatalf("settlement rows %q (%v); want 0.25 and 0.125 only", rows, err)
	}
	if _, err := s.SettleSpend(ctx, "nope", 1); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a settlement of an unknown task = %v, want not found", err)
	}

	ids, err := s.UnsettledTasks(ctx, 2*time.Hour)
	if err != nil || !slices.Contains(ids, "s-cut") {
		t.Fatalf("unsettled past 2h = %v, %v; want s-cut among them", ids, err)
	}
	if _, err := s.SettleSpendFinal(ctx, "s-cut", 0.2751); err != nil {
		t.Fatal(err)
	}
	near("the final settlement", spent("s-cut"), 0.2751)
	var cut string
	if err := s.DB().QueryRowContext(ctx, `SELECT round(eur::numeric, 4)::text || ' ' || (ledger.day = tasks.finished_at::date)::text FROM ledger JOIN tasks ON tasks.id = ledger.task_id
		WHERE ledger.task_id = 's-cut' AND ledger.kind = 'settlement'`).Scan(&cut); err != nil || cut != "-0.2016 true" {
		t.Fatalf("the settlement row %q (%v); want -0.2016 on the finish day", cut, err)
	}
	if ids, _ := s.UnsettledTasks(ctx, 2*time.Hour); slices.Contains(ids, "s-cut") {
		t.Fatalf("unsettled %v still lists s-cut after its final settlement", ids)
	}
	if _, err := s.SettleSpendFinal(ctx, "s-cut", 0.1); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a second final settlement = %v, want not found: it settles once", err)
	}
}

// One live card per issue and per roadmap item: a second filing is refused naming the
// holder, a final card frees its issue, and another repository's number is another issue.
func TestASecondCardOnAnIssueOrARoadmapItemIsRefusedNamingTheHolder(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	file := func(id string, issue int64, repository string, item int) error {
		return s.CreateTask(ctx, factoryd.Task{ID: id, Status: "queued", Repository: repository, Kind: "agent", Track: "direct", Objective: "o", IssueNumber: issue, RoadmapItem: item})
	}
	if err := file("t-first", 1109, repo, 0); err != nil {
		t.Fatal(err)
	}
	if err := file("t-second", 1109, repo, 0); err == nil || !strings.Contains(err.Error(), "t-first already holds issue 1109") {
		t.Fatalf("a second live card on the issue: %v", err)
	}
	if err := file("t-other", 1109, "sf/another", 0); err != nil {
		t.Fatalf("another repository's issue: %v", err)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-first'`); err != nil {
		t.Fatal(err)
	}
	if err := file("t-second", 1109, repo, 0); err != nil {
		t.Fatalf("a done card frees its issue: %v", err)
	}
	if err := file("r-first", 2001, repo, 7); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 'r-first'`); err != nil {
		t.Fatal(err)
	}
	var refusal *factoryd.Refusal
	if err := file("r-second", 2002, repo, 7); !errors.As(err, &refusal) || refusal.Holder != "r-first" {
		t.Fatalf("a second filing of roadmap item 7 = %v; want a refusal naming r-first even though it is done", err)
	}
	if err := file("r-other", 2003, "sf/another", 7); err != nil {
		t.Fatalf("another repository's item 7: %v", err)
	}
}

// A webhook delivery is recorded once and forgotten after thirty days, a comment is
// stored once per task and kind whichever path saw it first, a claim to signal a comment is
// exclusive, and the change requests no session answered since are the agent's to read.
func TestAWebhookAndACommentAreActedOnOnce(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.CreateTask(ctx, factoryd.Task{ID: "t1", Kind: "agent", Status: "running", Track: "direct", Repository: repo, Objective: "o", IssueNumber: 3}); err != nil {
		t.Fatal(err)
	}
	comment, err := s.InsertIntakeEvent(ctx, factoryd.IntakeEvent{TaskID: "t1", Kind: "pull_request_comment", Author: "sebastian", Body: "nit", CommentID: 80, Trusted: true})
	if err != nil || comment == 0 {
		t.Fatalf("the comment = %d, %v", comment, err)
	}
	if again, err := s.InsertIntakeEvent(ctx, factoryd.IntakeEvent{TaskID: "t1", Kind: "pull_request_comment", Author: "sebastian", Body: "nit", CommentID: 80, DeliveryID: "d-80"}); err != nil || again != 0 {
		t.Fatalf("the same comment again = %d, %v; want 0", again, err)
	}
	if claimed, err := s.SetSignalled(ctx, comment, true); err != nil || !claimed {
		t.Fatalf("the first claim = %v, %v", claimed, err)
	}
	if claimed, err := s.SetSignalled(ctx, comment, true); err != nil || claimed {
		t.Fatalf("the second claim = %v, %v; want it refused", claimed, err)
	}
	if got, err := s.UnaddressedChangeRequests(ctx, "t1"); err != nil || len(got) != 1 || got[0].ID != comment {
		t.Fatalf("unaddressed before any session = %+v, %v", got, err)
	}
	if err := s.InsertSession(ctx, factoryd.Session{ID: "s-after", TaskID: "t1", CreatedAt: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.UnaddressedChangeRequests(ctx, "t1"); err != nil || len(got) != 0 {
		t.Fatalf("unaddressed after a session = %+v, %v; want none", got, err)
	}
	if seen, err := s.DeliverySeen(ctx, "d-1"); err != nil || seen {
		t.Fatalf("an unseen delivery = %v, %v", seen, err)
	}
	for range 2 {
		if err := s.RecordDelivery(ctx, "d-1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE webhook_deliveries SET received_at = now() - interval '31 days' WHERE id = 'd-1'`); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDelivery(ctx, "d-2"); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneDeliveries(ctx, 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"d-1": false, "d-2": true} {
		if seen, _ := s.DeliverySeen(ctx, id); seen != want {
			t.Fatalf("after the prune %s is seen %v, want %v", id, seen, want)
		}
	}
}

// A card counts as touched by a person once a person other than the bot commented on it or
// answered its question, so the factory does not close a card a person is working on.
func TestACardIsTouchedByAPersonNotByTheBot(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for i, id := range []string{"t-bot", "t-member", "t-park", "t-none"} {
		if err := s.CreateTask(ctx, factoryd.Task{ID: id, Status: "waiting-human", Objective: "o", Repository: repo, Kind: "human", Track: "direct", IssueNumber: int64(10 + i)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []factoryd.IntakeEvent{
		{TaskID: "t-bot", Kind: "issue_comment", Author: "factory-bot", CommentID: 1},
		{TaskID: "t-bot", Kind: factoryd.IntakeHandover, Author: factoryd.FactoryDecider, CommentID: 2},
		{TaskID: "t-member", Kind: "issue_comment", Author: "factory-bot", CommentID: 3},
		{TaskID: "t-member", Kind: "issue_comment", Author: "sebastian", CommentID: 4},
	} {
		if _, err := s.InsertIntakeEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Record(ctx, factoryd.Event{Repository: repo, TaskID: "t-park", Kind: factoryd.EventQuestionAnswered, Actor: "sebastian", Via: factoryd.ViaConsole}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"t-bot": false, "t-member": true, "t-park": true, "t-none": false} {
		if got, err := s.TouchedByPerson(ctx, id, "factory-bot"); err != nil || got != want {
			t.Errorf("TouchedByPerson(%s) = %v, %v; want %v", id, got, err, want)
		}
	}
}

// A new session of a card starts without the earlier session's reproduction filing, so the
// gate never counts a filing on a change a later session made; the first write of a merge
// commit stands.
func TestANewSessionStartsWithoutTheLastFilingAndAMergeCommitIsWrittenOnce(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.CreateTask(ctx, factoryd.Task{ID: "t-a", Kind: "agent", Status: "running", Track: "direct", Repository: repo, Source: factoryd.SourceAlert, Objective: "o"}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertSession(ctx, factoryd.Session{ID: "s-1", TaskID: "t-a", Model: "factory/small"}); err != nil {
		t.Fatal(err)
	}
	filed := answers.ReproAnswer{Command: "go test ./x -run TestY", InTest: true}
	if err := s.SetAgentRepro(ctx, "t-a", filed); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t-a"); got.AgentRepro != filed {
		t.Fatalf("the filing of s-1 = %+v, want %+v", got.AgentRepro, filed)
	}
	if err := s.InsertSession(ctx, factoryd.Session{ID: "s-2", TaskID: "t-a", ParentSessionID: "s-1", Model: "factory/big"}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t-a"); got.AgentRepro != (answers.ReproAnswer{}) || got.ModelAlias != "factory/big" {
		t.Fatalf("after s-2 starts: filing %+v, model %q; want no filing and s-2's model", got.AgentRepro, got.ModelAlias)
	}
	for _, commit := range []string{"m-abc", "m-later"} {
		if err := s.SetTaskMergeCommit(ctx, "t-a", commit); err != nil {
			t.Fatal(err)
		}
	}
	if got, _, _ := s.Task(ctx, "t-a"); got.MergeCommit != "m-abc" {
		t.Fatalf("merge commit %q, want the first write m-abc", got.MergeCommit)
	}
}
