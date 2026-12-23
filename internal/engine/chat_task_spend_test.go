package engine_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A project's chat task is filed once a month, running, with the month's budget, and is no card.
// The next month files a new task and closes the last one. A raise of the policy's budget reaches
// the running task at its next ensure; a policy below a funded budget leaves the fund standing.
func TestAChatTaskIsFiledOncePerMonthAndItsBudgetNeverFalls(t *testing.T) {
	s, ctx := factorydtest.Store(t, "engine"), context.Background()
	oct := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	got, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, oct)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "t-chat-linkshort-2026-10" || got.Kind != kernel.KindChat || got.Status != "running" || got.BudgetEUR != 5 ||
		got.Repository != "linkshort/linkshort" || got.Gate != "" || !slices.Equal(got.RequiredCapabilities, []string{policy.ClassChat}) {
		t.Fatalf("chat task = %+v", got)
	}
	again, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 3, oct.Add(20*24*time.Hour))
	if err != nil || again.ID != got.ID || again.BudgetEUR != 5 {
		t.Fatalf("the month's second call = %+v, %v: want the first task, budget 5", again, err)
	}
	other, err := s.EnsureChatTask(ctx, "code", "sf/code", 5, oct)
	if err != nil {
		t.Fatal(err)
	}
	nov, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 3, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || nov.ID != "t-chat-linkshort-2026-11" || nov.BudgetEUR != 3 || nov.Status != "running" {
		t.Fatalf("November = %+v, %v", nov, err)
	}
	if was, _, err := s.Task(ctx, got.ID); err != nil || was.Status != "closed" || was.ClosingReason != "its month ended" || was.FinishedAt == nil {
		t.Fatalf("October once November is filed = %+v, %v: want closed as its month ended, finished", was, err)
	}
	if code, _, err := s.Task(ctx, other.ID); err != nil || code.Status != "running" {
		t.Fatalf("another project's chat task = %+v, %v: want it running", code, err)
	}
	if err := s.CreateTask(ctx, kernel.Task{ID: "t-card", Kind: "agent", Status: "queued", Repository: "linkshort/linkshort", IssueNumber: 4, Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	board, err := s.BoardTasks(ctx, "linkshort/linkshort")
	if err != nil {
		t.Fatal(err)
	}
	if len(board) != 1 || board[0].ID != "t-card" {
		t.Fatalf("board = %+v, want only t-card", board)
	}
	if other, err := s.BoardTasks(ctx, "sf/code"); err != nil || len(other) != 0 {
		t.Fatalf("sf/code's board = %+v, %v: want no card, its open task is a chat's", other, err)
	}
	if _, ok, err := s.BoardTask(ctx, got.ID); ok || err != nil {
		t.Fatalf("BoardTask(chat) = %v, %v: want none", ok, err)
	}

	// a policy raise reaches the running chat task, a lower policy never lowers a funded budget
	late := time.Date(2026, 10, 28, 22, 0, 0, 0, time.UTC)
	if got, err := s.EnsureChatTask(ctx, "code", "sf/code", 15, late); err != nil || got.BudgetEUR != 15 {
		t.Fatalf("the first ensure = %+v, %v: want budget 15", got, err)
	}
	if got, err := s.EnsureChatTask(ctx, "code", "sf/code", 30, late.Add(time.Hour)); err != nil || got.BudgetEUR != 30 {
		t.Fatalf("the ensure under a policy of 30 = %+v, %v: want budget 30", got, err)
	}
	if _, err := s.EnsureChatTask(ctx, "api", "sf/api", 15, late); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RaiseTaskBudget(ctx, "t-chat-api-2026-10", 3); err != nil {
		t.Fatal(err)
	}
	if got, err := s.EnsureChatTask(ctx, "api", "sf/api", 5, late.Add(time.Hour)); err != nil || got.BudgetEUR != 18 {
		t.Fatalf("the ensure under a policy of 5 after a fund to 18 = %+v, %v: want budget 18", got, err)
	}
}

// A project's month spend sums its tasks' ledger rows of that UTC month,
// the chat's as its own line and the check-ins and briefs booked on the
// chat as a line of that; another project's rows and another month's stay
// out. A task's lines sum its rows by kind and ref. A task's spend since a
// time sums its rows from that time on.
func TestASpendSumsTheLedgerRowsOfItsTasksAndItsTime(t *testing.T) {
	s, ctx := factorydtest.Store(t, "engine"), context.Background()
	oct := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	chat, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, oct)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []kernel.Task{{ID: "t-card", Kind: "agent", Status: "running", Repository: "linkshort/linkshort", IssueNumber: 4, Track: "direct"},
		{ID: "t-other", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 4, Track: "direct"}} {
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		task, day, ref string
		eur            float64
	}{
		{chat.ID, "2026-10-02", "checkin/big", 0.25}, {chat.ID, "2026-10-05", "brief/big", 0.125}, {chat.ID, "2026-10-11", "operator/big", 0.5},
		{chat.ID, "2026-10-12", "operator/big", 0.0625}, {"t-card", "2026-10-05", "checkin/big", 1.5},
		{"t-card", "2026-09-30", "x", 4}, {"t-card", "2026-11-01", "x", 8}, {"t-other", "2026-10-05", "x", 16},
	} {
		if _, err := s.DB().ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ($1, $2, 'model', $3, $4)`,
			row.task, row.day, row.ref, row.eur); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ProjectMonthSpend(ctx, "linkshort/linkshort", oct)
	if err != nil {
		t.Fatal(err)
	}
	if got != (kernel.ProjectSpend{EUR: 2.4375, ChatEUR: 0.9375, JudgmentEUR: 0.375, AllEUR: 2.4375}) {
		t.Fatalf("spend = %+v, want 2.4375 with the chat's 0.9375, of it 0.375 judgment, 2.4375 in all", got)
	}
	lines, err := s.TaskLines(ctx, chat.ID)
	want := []policy.CostLine{{Kind: "model", Ref: "brief/big", EUR: 0.125}, {Kind: "model", Ref: "checkin/big", EUR: 0.25}, {Kind: "model", Ref: "operator/big", EUR: 0.5625}}
	if err != nil || !slices.Equal(lines, want) {
		t.Fatalf("the chat's lines = %+v, %v; want %+v", lines, err, want)
	}

	// a task's spend since a time counts its rows from that time on
	since := time.Date(2026, 10, 21, 22, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		task string
		at   time.Time
		eur  float64
	}{
		{"t-since", since.Add(-time.Second), 4}, {"t-since", since, 0.25},
		{"t-since", since.Add(6 * 24 * time.Hour), 0.5}, {"t-card-since", since.Add(time.Hour), 8},
	} {
		if _, err := s.DB().ExecContext(ctx, `INSERT INTO ledger (task_id, kind, ref, eur, created_at) VALUES ($1, 'model', 'x', $2, $3)`,
			row.task, row.eur, row.at); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.TaskSpendSince(ctx, "t-since", since); err != nil || got != 0.75 {
		t.Fatalf("the spend since %s = %v, %v; want 0.75", since, got, err)
	}
}

// A project's month counts from its newest reset, as the gateway's project headroom does. The
// chat's booking before the reset is not counted, the card's after it is, and another project
// without a reset counts whole.
func TestAProjectsMonthSpendCountsFromItsNewestReset(t *testing.T) {
	s, ctx := factorydtest.Store(t, "engine"), context.Background()
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	chat, err := s.EnsureChatTask(ctx, "a", "a", 50, month)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []kernel.Task{{ID: "t-ra", Kind: "agent", Status: "running", Repository: "a", IssueNumber: 1, Track: "direct"},
		{ID: "t-rb", Kind: "agent", Status: "running", Repository: "b", IssueNumber: 1, Track: "direct"}} {
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	book := func(task string, at time.Time, eur float64) {
		t.Helper()
		if _, err := s.DB().ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur, created_at) VALUES ($1, $2, 'model', 'x', $3, $4)`,
			task, at.UTC().Format(policy.DateLayout), eur, at); err != nil {
			t.Fatal(err)
		}
	}
	book(chat.ID, month, 30)
	book("t-rb", month, 5)
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO audit (ts, task_id, decision, reason) VALUES ($1, 't-ra', $2, 'x')`, month, policy.RefusedProjectCap); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ProjectMonthSpend(ctx, "a", time.Now()); err != nil || got != (kernel.ProjectSpend{EUR: 30, ChatEUR: 30, AllEUR: 30, Hit: true}) {
		t.Fatalf("before the reset = %+v, %v, want 30 EUR, all of it the chat's, hit", got, err)
	}
	r, err := s.ResetCap(ctx, policy.CapProject, "a", "sebastian", 0)
	if err != nil {
		t.Fatal(err)
	}
	book("t-ra", r.At.Add(time.Millisecond), 10)
	got, err := s.ProjectMonthSpend(ctx, "a", r.At)
	if err != nil {
		t.Fatal(err)
	}
	if got.Reset == nil || *got.Reset != (policy.CapReset{ID: r.ID, Cap: policy.CapProject, Repository: "a", At: r.At, Login: "sebastian", BeforeEUR: 30}) {
		t.Fatalf("reset = %+v, want %+v with 30 EUR before", got.Reset, r)
	}
	if got.Reset = nil; got != (kernel.ProjectSpend{EUR: 10, AllEUR: 40}) {
		t.Fatalf("after the reset = %+v, want 10 EUR counted, none of it the chat's, 40 in all, no hit", got)
	}
	if got, err := s.ProjectMonthSpend(ctx, "b", r.At); err != nil || got != (kernel.ProjectSpend{EUR: 5, AllEUR: 5}) {
		t.Fatalf("b = %+v, %v, want 5 EUR whole and no reset", got, err)
	}
}

// The field repair of a card brief that the chat task pays for is the factory's judgment, as the brief is:
// of the chat's 0.5 + 0.125 + 0.03125 = 0.65625 EUR, the brief and its repair make 0.15625 EUR judgment.
func TestTheFieldRepairOnTheChatTaskIsJudgment(t *testing.T) {
	s, ctx := factorydtest.Store(t, "engine"), context.Background()
	oct := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	chat, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, oct)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		ref string
		eur float64
	}{{"operator/big", 0.5}, {"brief/big", 0.125}, {"field-repair/small", 0.03125}} {
		if _, err := s.DB().ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ($1, '2026-10-05', 'model', $2, $3)`,
			chat.ID, row.ref, row.eur); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ProjectMonthSpend(ctx, "linkshort/linkshort", oct)
	if err != nil || got.ChatEUR != 0.65625 || got.JudgmentEUR != 0.15625 {
		t.Fatalf("spend = %+v, %v; want the chat's 0.65625 EUR, of it 0.15625 judgment", got, err)
	}
	if !policy.JudgmentRef("field-repair/small") || policy.JudgmentRef("operator/big") {
		t.Errorf("JudgmentRef: field-repair/small %v, operator/big %v; want true, false", policy.JudgmentRef("field-repair/small"), policy.JudgmentRef("operator/big"))
	}
}

// A card's check-in cost is the ledger's: the rows of its check-in calls since the conversation
// began, a cut call's booked row among them, and not the rows of a case's conversation, of another
// card, of another purpose or from before.
func TestACheckinsCostIsWhatTheLedgerBookedForItsCard(t *testing.T) {
	s, ctx := factorydtest.Store(t, "engine"), context.Background()
	since := time.Now().Add(-time.Minute)
	db := s.DB()
	for _, r := range []struct {
		card, ref string
		kase      int
		eur       float64
		at        time.Time
	}{
		{"t-a", "checkin/big", 0, 0.05, since.Add(time.Second)},
		{"t-a", "checkin/big", 0, 0.03, since.Add(2 * time.Second)},
		{"t-a", "checkin/big", 7, 0.5, since.Add(time.Second)},
		{"t-a", "brief/big", 0, 0.4, since.Add(time.Second)},
		{"t-b", "checkin/big", 0, 0.3, since.Add(time.Second)},
		{"t-a", "checkin/big", 0, 0.2, since.Add(-time.Hour)},
	} {
		if _, err := db.ExecContext(ctx, `INSERT INTO ledger (task_id, kind, ref, card, case_id, eur, created_at) VALUES ('t-chat', 'model', $1, $2, $3, $4, $5)`,
			r.ref, r.card, r.kase, r.eur, r.at); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.CheckinSpent(ctx, "t-a", since); err != nil || got != 0.08 {
		t.Fatalf("CheckinSpent(t-a) = %v, %v; want 0.05 + 0.03 = 0.08", got, err)
	}
}
