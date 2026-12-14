package messenger_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A project's chat task is filed once a month, running, with the month's budget. A later call
// that month changes nothing, the next month files a new task and closes the last one, and none is a card.
func TestAChatTaskIsFiledOncePerMonthAndNoCard(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	oct := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	got, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, oct)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "t-chat-linkshort-2026-10" || got.Kind != factoryd.KindChat || got.Status != "running" || got.BudgetEUR != 5 ||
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
}

// A raise of the policy's monthly chat budget reaches the month's running
// chat task at its next ensure, and a policy below a funded budget leaves
// the fund standing: the budget never falls.
func TestAPolicyRaiseReachesTheChatTaskButNeverLowersIt(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	oct := time.Date(2026, 10, 28, 22, 0, 0, 0, time.UTC)
	if got, err := s.EnsureChatTask(ctx, "code", "sf/code", 15, oct); err != nil || got.BudgetEUR != 15 {
		t.Fatalf("the first ensure = %+v, %v: want budget 15", got, err)
	}
	if got, err := s.EnsureChatTask(ctx, "code", "sf/code", 30, oct.Add(time.Hour)); err != nil || got.BudgetEUR != 30 {
		t.Fatalf("the ensure under a policy of 30 = %+v, %v: want budget 30", got, err)
	}
	if _, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 15, oct); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RaiseTaskBudget(ctx, "t-chat-linkshort-2026-10", 3); err != nil {
		t.Fatal(err)
	}
	if got, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, oct.Add(time.Hour)); err != nil || got.BudgetEUR != 18 {
		t.Fatalf("the ensure under a policy of 5 after a fund to 18 = %+v, %v: want budget 18", got, err)
	}
}

// A project's month spend sums its tasks' ledger rows of that UTC month,
// the chat's as its own line; another project's rows and another month's
// stay out.
func TestAProjectsMonthSpendSumsItsTasksLedgerRows(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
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
		task, day string
		eur       float64
	}{
		{chat.ID, "2026-10-02", 0.25}, {chat.ID, "2026-10-11", 0.5}, {"t-card", "2026-10-05", 1.5},
		{"t-card", "2026-09-30", 4}, {"t-card", "2026-11-01", 8}, {"t-other", "2026-10-05", 16},
	} {
		if _, err := s.DB().ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ($1, $2, 'model', 'x', $3)`,
			row.task, row.day, row.eur); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ProjectMonthSpend(ctx, "linkshort/linkshort", oct)
	if err != nil {
		t.Fatal(err)
	}
	if got != (factoryd.ProjectSpend{EUR: 2.25, ChatEUR: 0.75, AllEUR: 2.25}) {
		t.Fatalf("spend = %+v, want 2.25 with the chat's 0.75, 2.25 in all", got)
	}
}

// A project's month counts from its newest reset, as the gateway's project headroom does. The
// chat's booking before the reset is not counted, the card's after it is, and another project
// without a reset counts whole.
func TestAProjectsMonthSpendCountsFromItsNewestReset(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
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
	if got, err := s.ProjectMonthSpend(ctx, "a", time.Now()); err != nil || got != (factoryd.ProjectSpend{EUR: 30, ChatEUR: 30, AllEUR: 30, Hit: true}) {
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
	if got.Reset = nil; got != (factoryd.ProjectSpend{EUR: 10, AllEUR: 40}) {
		t.Fatalf("after the reset = %+v, want 10 EUR counted, none of it the chat's, 40 in all, no hit", got)
	}
	if got, err := s.ProjectMonthSpend(ctx, "b", r.At); err != nil || got != (factoryd.ProjectSpend{EUR: 5, AllEUR: 5}) {
		t.Fatalf("b = %+v, %v, want 5 EUR whole and no reset", got, err)
	}
}

// A task's spend since a time sums its ledger rows booked from that time
// on: an earlier row of the task and another task's row stay out.
func TestATasksSpendSinceSumsItsLaterLedgerRows(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	since := time.Date(2026, 10, 21, 22, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		task string
		at   time.Time
		eur  float64
	}{
		{"t-chat-code-2026-10", since.Add(-time.Second), 4}, {"t-chat-code-2026-10", since, 0.25},
		{"t-chat-code-2026-10", since.Add(6 * 24 * time.Hour), 0.5}, {"t-card", since.Add(time.Hour), 8},
	} {
		if _, err := s.DB().ExecContext(ctx, `INSERT INTO ledger (task_id, kind, ref, eur, created_at) VALUES ($1, 'model', 'x', $2, $3)`,
			row.task, row.eur, row.at); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.TaskSpendSince(ctx, "t-chat-code-2026-10", since); err != nil || got != 0.75 {
		t.Fatalf("the spend since %s = %v, %v; want 0.75", since, got, err)
	}
}

// ProjectMonthSpend's Hit is a refused_project_cap row of a task of the repository in the month.
// Another repository's row and last month's stay out.
func TestTheMonthSpendHitIsARefusedProjectCapOfTheMonth(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat"), context.Background()
	oct := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	for _, task := range []kernel.Task{{ID: "t-a", Kind: "agent", Status: "running", Repository: "a/a", IssueNumber: 1, Track: "direct"},
		{ID: "t-b", Kind: "agent", Status: "running", Repository: "b/b", IssueNumber: 1, Track: "direct"}} {
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func(task string, ts time.Time) {
		t.Helper()
		if _, err := s.DB().ExecContext(ctx, `INSERT INTO audit (ts, task_id, decision, reason) VALUES ($1, $2, $3, 'x')`, ts, task, policy.RefusedProjectCap); err != nil {
			t.Fatal(err)
		}
	}
	refuse("t-a", time.Date(2026, 9, 30, 23, 59, 0, 0, time.UTC))
	refuse("t-b", time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC))
	if got, err := s.ProjectMonthSpend(ctx, "a/a", oct); err != nil || got.Hit {
		t.Fatalf("hit = %v, %v with last month's refusal and another repository's, want false", got.Hit, err)
	}
	refuse("t-a", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	if got, err := s.ProjectMonthSpend(ctx, "a/a", oct); err != nil || !got.Hit {
		t.Fatalf("hit = %v, %v with a refusal on the month's first instant, want true", got.Hit, err)
	}
}

// A chat task's id names the project and the month; in the month its
// registration began it also names the registration's start.
func TestAChatTaskIDNamesTheProjectAndTheMonth(t *testing.T) {
	registered := time.Date(2026, 12, 10, 6, 20, 1, 0, time.UTC)
	for _, c := range []struct {
		registered, at time.Time
		want           string
	}{
		{time.Date(2026, 9, 28, 18, 48, 38, 0, time.UTC), time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC), "t-chat-a-2026-12"},
		{registered, time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC), "t-chat-a-10T062001-2026-12"},
		{registered, time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC), "t-chat-a-10T062001-2026-12"},
		{registered, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), "t-chat-a-2027-01"},
		{time.Time{}, time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC), "t-chat-a-2026-12"},
		{time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC), "t-chat-a-2026-12"},
	} {
		got := factoryd.ChatTaskID("a", c.registered, c.at)
		if got != c.want {
			t.Errorf("ChatTaskID(a, %s, %s) = %s; want %s", c.registered, c.at, got, c.want)
		}
		if month := c.at.Format("2006-01"); !strings.HasSuffix(got, month) {
			t.Errorf("ChatTaskID %s does not end in its month %s", got, month)
		}
	}
}
