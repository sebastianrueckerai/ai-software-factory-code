package console_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

func boardReadsStore(t *testing.T) *messenger.Store {
	t.Helper()
	return &messenger.Store{PGStore: factorydtest.Store(t, "console")}
}

// A card's change is live when a green run covers it, and the board speaks the forge's run
// numbers, not the API ids the store keeps. A carried card is held on the finished page and
// off the board until a green run at or after its carry run; a card finished before the chain
// recorded runs and a card with no pull request read live; a merged card nothing carries
// does not; a failed card whose pull request never merged stays among the finished.
func TestTheBoardReadsAChainCoverageAndTheForgesRunNumbers(t *testing.T) {
	ctx := context.Background()
	s := boardReadsStore(t)
	const repo = "sf/chain"
	for _, tk := range []kernel.Task{
		{ID: "c-hold", Status: "done", PRNumber: 7},
		{ID: "c-era", Status: "done", PRNumber: 8},
		{ID: "c-nopr", Status: "done"},
		{ID: "c-merged", Status: "merged", PRNumber: 9},
		{ID: "c-failed", Status: "failed", PRNumber: 11},
	} {
		tk.BudgetEUR, tk.Repository, tk.Kind, tk.Track = 1, repo, "agent", "direct"
		if err := s.CreateTask(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	for id, ago := range map[string]string{"c-hold": "20 minutes", "c-nopr": "25 minutes", "c-era": "90 minutes", "c-merged": "30 minutes", "c-failed": "10 minutes"} {
		if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET finished_at = now() - $2::interval WHERE id = $1`, id, ago); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		pr         int64
		sha        string
		run, index int64
		status     string
	}{{7, "e10", 3356, 2260, "failure"}} {
		if err := s.RecordChainRun(ctx, repo, row.pr, row.sha, row.run, row.index, row.status); err != nil {
			t.Fatal(err)
		}
	}
	live := func(id string) cardfaces.BoardTask {
		t.Helper()
		b, ok, err := s.BoardTask(ctx, id)
		if err != nil || !ok {
			t.Fatalf("BoardTask(%s) = %v, %v", id, ok, err)
		}
		return b
	}
	finished := func() []string {
		t.Helper()
		got, _, err := s.FinishedTasks(ctx, factoryd.FinishedQuery{Repository: repo, Statuses: cases.FinalStatuses, Since: time.Now().Add(-7 * 24 * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return boardIDs(got)
	}
	if got := finished(); !slices.Equal(got, []string{"c-failed", "c-nopr", "c-era"}) {
		t.Fatalf("finished = %v; want the failed card, the card with no pull request and the one from before the chain, and not the carried one", got)
	}
	if b := live("c-hold"); b.ChainLive || b.ChainRun != 2260 {
		t.Fatalf("the carried card reads live %v on run %d; want held, on the forge's number 2260 and not the API id 3356", b.ChainLive, b.ChainRun)
	}
	if !live("c-era").ChainLive || !live("c-nopr").ChainLive || live("c-merged").ChainLive {
		t.Fatal("the grandfathered and the pull-request-less card must read live, the uncarried merged card not")
	}
	if err := s.RecordChainHead(ctx, repo, "e11", 3355, 2259, "success"); err != nil {
		t.Fatal(err)
	}
	if b := live("c-hold"); b.ChainGreen != 2259 || b.ChainLive {
		t.Fatalf("green %d, live %v; want green 2259 holding the card carried at 2260", b.ChainGreen, b.ChainLive)
	}
	if err := s.RecordChainHead(ctx, repo, "e12", 3358, 2260, "success"); err != nil {
		t.Fatal(err)
	}
	if b := live("c-hold"); b.ChainGreen != 2260 || !b.ChainLive {
		t.Fatalf("green %d, live %v; want green 2260 covering the card", b.ChainGreen, b.ChainLive)
	}
	if got := finished(); !slices.Equal(got, []string{"c-failed", "c-hold", "c-nopr", "c-era"}) {
		t.Fatalf("finished = %v once a green run covers it; want the covered card among them", got)
	}
}

// A merged card reads the issue of the newest roll that carries its pull request; a failed
// request, another repository's and a done card read none.
func TestAMergedCardReadsTheIssueOfTheNewestRollThatCarriesIt(t *testing.T) {
	ctx := context.Background()
	s := boardReadsStore(t)
	const repo = "sf/rolls"
	for _, c := range []struct {
		id, status string
		pr         int64
		source     string
		issue      int64
	}{
		{"m-a", "merged", 7, "", 0}, {"m-b", "merged", 8, "", 0},
		{"roll-old", "done", 0, kernel.SourceRoll, 1100}, {"roll-new", "running", 0, kernel.SourceRoll, 1162},
	} {
		if err := s.CreateTask(ctx, kernel.Task{ID: c.id, Status: c.status, PRNumber: c.pr, Source: c.source, IssueNumber: c.issue, BudgetEUR: 1, Repository: repo, Kind: "agent", Objective: "x", Track: "direct"}); err != nil {
			t.Fatal(err)
		}
	}
	req := func(sha, state, task string, prs ...int64) {
		t.Helper()
		if err := s.InsertRollRequest(ctx, factoryd.RollRequest{SHA: sha, Repository: repo, RunID: 1, State: state, TaskID: task, PRs: prs}); err != nil {
			t.Fatal(err)
		}
	}
	issue := func(id string) (int64, string) {
		t.Helper()
		b, ok, err := s.BoardTask(ctx, id)
		if err != nil || !ok {
			t.Fatalf("BoardTask %s = %v, %v", id, ok, err)
		}
		return b.RollIssue, b.RollID
	}
	req("s1", "merged", "roll-old", 7)
	if n, id := issue("m-a"); n != 1100 || id != "roll-old" {
		t.Fatalf("under a merged roll: %d on %q, want 1100 on roll-old", n, id)
	}
	req("s2", "opened", "roll-new", 7)
	if n, _ := issue("m-a"); n != 1162 {
		t.Fatalf("under an opened roll too: %d, want the newest, 1162", n)
	}
	if n, _ := issue("m-b"); n != 0 {
		t.Fatalf("a request that does not carry pr 8 gave m-b %d, want 0", n)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE roll_requests SET state = 'failed' WHERE sha = 's2'`); err != nil {
		t.Fatal(err)
	}
	if n, _ := issue("m-a"); n != 1100 {
		t.Fatalf("a failed request counted: %d, want 1100", n)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done' WHERE id = 'm-a'`); err != nil {
		t.Fatal(err)
	}
	if n, _ := issue("m-a"); n != 0 {
		t.Fatalf("a done card under a merged roll: %d, want 0", n)
	}
}

// A helper task is a step of its parent's life, never a card: the board's reads put each
// unended helper on its parent, and an ended helper leaves the page. The point read and the
// list carry the task row's holds.
func TestTheBoardsReadsPutHelpersOnTheirParentAndNetTheHolds(t *testing.T) {
	ctx := context.Background()
	s := boardReadsStore(t)
	const repo = "sf/helpers"
	now := time.Now()
	for _, c := range []struct {
		id, status, source, parent string
		created                    time.Duration
		spent                      float64
	}{
		{"h-card", "running", kernel.SourceWebhook, "", 2 * time.Hour, 4.5},
		{"h-size", "done", kernel.SourceSizing, "h-card", 110 * time.Minute, 0},
		{"h-screen", "waiting-human", kernel.SourceScreening, "h-card", 100 * time.Minute, 0},
	} {
		tk := kernel.Task{ID: c.id, Status: c.status, BudgetEUR: 5, SpentEUR: c.spent, Repository: repo, Kind: "agent", Objective: "x", Track: policy.TrackDirect, Source: c.source, Parent: c.parent}
		if err := s.CreateTask(ctx, tk); err != nil {
			t.Fatal(err)
		}
		finished := any(nil)
		if c.status == "done" {
			finished = now.Add(-time.Minute)
		}
		if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET created_at = $2, finished_at = $3 WHERE id = $1`, c.id, now.Add(-c.created), finished); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO holds (task_id, kind, ref, eur, expires_at) VALUES ('h-card', 'model', 'small', 0.4, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	board, err := s.BoardTasks(ctx, repo)
	if err != nil || !slices.Equal(boardIDs(board), []string{"h-card"}) || !slices.Equal(boardIDs(board[0].Helpers), []string{"h-screen"}) {
		t.Fatalf("BoardTasks = %v, %v; want the card alone with its unended screening on it", boardIDs(board), err)
	}
	if board[0].HeldEUR != 0.4 {
		t.Fatalf("the list holds %v EUR, want 0.40", board[0].HeldEUR)
	}
	b, ok, err := s.BoardTask(ctx, "h-card")
	if err != nil || !ok || b.HeldEUR != 0.4 || b.EnforcedSpent() != 4.9 || kernel.Cents(b.Left()) != 10 {
		t.Fatalf("BoardTask = held %v, enforced %v, left %v (%v); want 0.40, 4.90 and 0.10", b.HeldEUR, b.EnforcedSpent(), b.Left(), err)
	}
	if got := boardIDs(b.Helpers); !slices.Equal(got, []string{"h-screen"}) {
		t.Fatalf("the point read's helpers = %v, want the screening", got)
	}
}

// A card is closed at the human when its newest ask or settling event is the factory's
// withdrawal with a reason; a new ask, an answer or a human's withdrawal leaves it out.
func TestAClosedAskNamesTheFactorysNewestClose(t *testing.T) {
	ctx := context.Background()
	s := boardReadsStore(t)
	at := time.Date(2026, 11, 24, 7, 30, 32, 0, time.UTC)
	reason := "the month cap's count was reset at 07:30 UTC by sebastian"
	moments := kernel.Moments{{At: at, Layout: kernel.LayoutClock}}
	row := func(task, kind, actor string, detail map[string]any) {
		t.Helper()
		if _, err := s.Record(ctx, kernel.Event{Repository: "sf/asks", TaskID: task, Kind: kind, Actor: actor, Via: kernel.ViaFactoryd, Detail: detail}); err != nil {
			t.Fatal(err)
		}
	}
	status := func(task, st, gate string) {
		row(task, kernel.EventTaskStatus, kernel.FactoryDecider, map[string]any{"status": st, "gate": gate})
	}
	withdrawn := func(task, actor string) {
		row(task, kernel.EventQuestionWithdrawn, actor, map[string]any{"reason": reason, "moments": moments})
	}
	closed := func(task string) {
		row(task, kernel.EventQuestionAsked, kernel.FactoryDecider, map[string]any{"question": "q"})
		status(task, "waiting-human", "ask")
		status(task, "in-review", "resume")
		withdrawn(task, kernel.FactoryDecider)
	}
	closed("a-a")
	status("a-a", "running", "intake")
	closed("a-b")
	status("a-b", "running", "intake")
	status("a-b", "in-review", "checks")
	withdrawn("a-c", kernel.FactoryDecider)
	row("a-c", kernel.EventQuestionAsked, kernel.FactoryDecider, map[string]any{"question": "q"})
	withdrawn("a-d", kernel.FactoryDecider)
	row("a-d", kernel.EventQuestionAnswered, "sebastian", map[string]any{"answer": "a"})
	withdrawn("a-e", "sebastian")

	got, err := s.ClosedAsks(ctx, []string{"a-a", "a-b", "a-c", "a-d", "a-e", "a-none"})
	if err != nil || len(got) != 2 {
		t.Fatalf("ClosedAsks = %+v, %v; want a-a and a-b alone", got, err)
	}
	for id, statuses := range map[string]int{"a-a": 1, "a-b": 2} {
		c := got[id]
		if c.Reason != reason || c.Statuses != statuses || len(c.Moments) != 1 || !c.Moments[0].At.Equal(at) || c.Moments[0].Layout != kernel.LayoutClock || c.At.IsZero() {
			t.Errorf("ClosedAsks[%s] = %+v, want the reason, its moment and %d statuses", id, c, statuses)
		}
	}
}
