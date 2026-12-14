package freeze_test

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const chatID = "t-chat-linkshort-2026-11"

// chatBudget is the chat budget's cards on a store and a fake Forgejo
// holding sf/linkshort, the project linkshort's repository.
type chatBudget struct {
	s     *factoryd.PGStore
	f     *forgetest.Forgejo
	cards *factoryd.ChatBudgetCards
	p     kernel.Project
}

func newChatBudget(t *testing.T) *chatBudget {
	t.Helper()
	s := pgStore(t)
	f, fj := newForge(t, "sf/linkshort")
	projects(t, s, "linkshort")
	return &chatBudget{s: s, f: f, cards: &factoryd.ChatBudgetCards{Store: s, Forgejo: fj, Timeline: timeline(t, s)},
		p: kernel.Project{Name: "linkshort", Repository: "sf/linkshort"}}
}

// chat stores the running chat task of November at budget and spent.
func (c *chatBudget) chat(t *testing.T, budget, spent float64) kernel.Task {
	t.Helper()
	chat := kernel.Task{ID: chatID, Kind: factoryd.KindChat, Status: "running", Repository: "sf/linkshort", BudgetEUR: budget, SpentEUR: spent}
	create(t, c.s, chat)
	return chat
}

func (c *chatBudget) raise(t *testing.T, budget float64) {
	t.Helper()
	exec(t, c.s, `UPDATE tasks SET budget_eur = $2 WHERE id = $1`, chatID, budget)
}

var nov10 = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

// A stop files one human card on the project's repository with its ask,
// and a second stop at the same budget files none. The same budget in its
// month leaves the card; a raise closes it with its reason; a stop at the
// raised budget files a new card, which the month's turn closes.
func TestAChatStopFilesOneCardThatARaiseOrTheMonthsTurnCloses(t *testing.T) {
	ctx := context.Background()
	c := newChatBudget(t)
	chat := c.chat(t, 50, 49.96)
	for range 2 {
		if err := c.cards.File(ctx, c.p, chat); err != nil {
			t.Fatal(err)
		}
	}
	open := waiting(t, c.s)
	if len(open) != 1 || open[0].Source != factoryd.SourceChatBudget || open[0].Kind != "human" || open[0].Parent != chatID || open[0].BudgetEUR != 50 ||
		open[0].Repository != "sf/linkshort" || open[0].IssueNumber != 1 {
		t.Fatalf("cards = %+v, want one human card of the chat task at 50 on sf/linkshort#1", open)
	}
	if n := issues(c.f, "sf/linkshort"); n != 1 {
		t.Fatalf("issues on sf/linkshort = %d, want 1", n)
	}
	want := factoryd.HumanQuestion{
		Ask: "The chat's budget for November is spent. Add money to it?",
		Why: "Until it is raised, the project agent judges no stopped card, so every stop comes to you.",
		Info: "The project spent 49.96 EUR of the chat's budget of 50.00 EUR in 2026-11. The budget pays the chat and the judgment of stopped cards. " +
			"Until it is raised or the UTC month turns, no stopped card is judged, so every stop comes to Needs you.\n\nAdd money to the chat raises it here, and so does Fund and go on in the chat thread that hit the stop. Only a human who approves the project can do either. The raise ends this card.",
		Choices:  []factoryd.QuestionChoice{{Value: factoryd.AnswerFundChat, Label: "Add money to the chat"}, {Value: factoryd.AnswerPark, Label: "Not now"}, {Value: factoryd.AnswerNoted, Label: "Noted"}},
		Happened: "The chat spent 49.96 EUR of its 50.00 EUR for November.",
		Waits:    "Every stopped card comes to you until the budget is raised or the month ends.",
	}
	if got := ask(t, c.s, open[0].ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("the ask = %+v, want %+v", got, want)
	}
	if got := factoryd.ChatBudgetQuestion(chat); !reflect.DeepEqual(got, want) {
		t.Fatalf("ChatBudgetQuestion = %+v, want %+v", got, want)
	}

	if err := c.cards.Check(ctx, nov10); err != nil {
		t.Fatal(err)
	}
	if got := task(t, c.s, open[0].ID); got.Status != "waiting-human" {
		t.Fatalf("under the same budget in its month the card is %s, want waiting-human", got.Status)
	}
	c.raise(t, 60)
	if err := c.cards.Check(ctx, nov10); err != nil {
		t.Fatal(err)
	}
	if got := task(t, c.s, open[0].ID); got.Status != "done" {
		t.Fatalf("after the raise the card is %s, want done", got.Status)
	}
	if got := comments(c.f, "sf/linkshort", 1); !slices.Equal(got, []string{"The judgment budget is 60.00 EUR for 2026-11: the card closes."}) || state(c.f, "sf/linkshort", 1) != "closed" {
		t.Fatalf("issue #1: comments %q, %s; want the raise's and closed", got, state(c.f, "sf/linkshort", 1))
	}

	chat.BudgetEUR = 60
	if err := c.cards.File(ctx, c.p, chat); err != nil {
		t.Fatal(err)
	}
	second := waiting(t, c.s)
	if len(second) != 1 || second[0].ID == open[0].ID || second[0].BudgetEUR != 60 {
		t.Fatalf("after the stop at 60 the cards = %+v, want a new card at 60", second)
	}
	if err := c.cards.Check(ctx, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if got := comments(c.f, "sf/linkshort", second[0].IssueNumber); !slices.Equal(got, []string{"The UTC month 2026-11 ended: the card closes."}) {
		t.Fatalf("close comments = %q", got)
	}
}

// A raise's check and the loop's at the same moment close the card once:
// one close comment, not eight.
func TestEightChecksAtOnceCloseTheCardOnce(t *testing.T) {
	ctx := context.Background()
	c := newChatBudget(t)
	chat := c.chat(t, 50, 0)
	if err := c.cards.File(ctx, c.p, chat); err != nil {
		t.Fatal(err)
	}
	open := waiting(t, c.s)
	c.raise(t, 60)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := c.cards.Check(ctx, nov10); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := task(t, c.s, open[0].ID); got.Status != "done" {
		t.Fatalf("after the raise the card is %s, want done", got.Status)
	}
	if got := comments(c.f, "sf/linkshort", open[0].IssueNumber); !slices.Equal(got, []string{"The judgment budget is 60.00 EUR for 2026-11: the card closes."}) {
		t.Fatalf("close comments = %q, want one", got)
	}
}

// Eight stops at the same moment file one card and one issue.
func TestEightStopsAtOnceFileOneCard(t *testing.T) {
	ctx := context.Background()
	c := newChatBudget(t)
	c.cards.Timeline = nil
	chat := c.chat(t, 50, 0)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := c.cards.File(ctx, c.p, chat); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if open, issues := waiting(t, c.s), issues(c.f, "sf/linkshort"); len(open) != 1 || issues != 1 {
		t.Fatalf("8 stops at once filed %d cards and %d issues, want 1 and 1", len(open), issues)
	}
}

// A Forgejo outage at the stop leaves its card to the loop: Check files it
// once Forgejo answers, once, and files none for a card a human closed by
// hand. A stop the chat's budget was raised above files nothing.
func TestTheCheckFilesTheCardOfAStopThatHasNone(t *testing.T) {
	ctx := context.Background()
	c := newChatBudget(t)
	fl, fj := withFaults(t, c.f)
	c.cards.Forgejo = fj
	c.chat(t, 50, 0)
	if err := c.cards.Check(ctx, nov10); err != nil || issues(c.f, "sf/linkshort") != 0 {
		t.Fatalf("with no stop recorded Check = %v, issues %d, want nil and 0", err, issues(c.f, "sf/linkshort"))
	}
	record(t, c.s, kernel.Event{Repository: "sf/linkshort", TaskID: chatID, Kind: factoryd.EventChatBudgetSpent, Detail: map[string]any{"budget_eur": 50.0}})
	for range 3 {
		record(t, c.s, kernel.Event{Repository: "sf/linkshort", TaskID: chatID, Kind: factoryd.EventChatFunded})
	}
	fl.set(http.StatusServiceUnavailable, anyRequest)
	if err := c.cards.Check(ctx, nov10); err == nil || issues(c.f, "sf/linkshort") != 0 {
		t.Fatalf("during the outage Check = %v, issues %d, want an error and 0", err, issues(c.f, "sf/linkshort"))
	}
	fl.set(0, nil)
	for range 2 {
		if err := c.cards.Check(ctx, nov10); err != nil {
			t.Fatal(err)
		}
	}
	open := waiting(t, c.s)
	if len(open) != 1 || issues(c.f, "sf/linkshort") != 1 || open[0].BudgetEUR != 50 || open[0].Parent != chatID {
		t.Fatalf("after the outage: cards %+v, issues %d; want one card at 50 of the chat task", open, issues(c.f, "sf/linkshort"))
	}
	if err := c.s.TransitionTask(ctx, open[0].ID, []string{"waiting-human"}, "done"); err != nil {
		t.Fatal(err)
	}
	if err := c.cards.Check(ctx, nov10); err != nil || issues(c.f, "sf/linkshort") != 1 {
		t.Fatalf("after a human closed it Check = %v, issues %d, want nil and 1", err, issues(c.f, "sf/linkshort"))
	}
	c.raise(t, 70)
	exec(t, c.s, `DELETE FROM tasks WHERE id = $1`, open[0].ID)
	if err := c.cards.Check(ctx, nov10); err != nil || issues(c.f, "sf/linkshort") != 1 {
		t.Fatalf("with the budget raised above the stop Check = %v, issues %d, want nil and 1", err, issues(c.f, "sf/linkshort"))
	}
}

// A stop of a chat whose project the store does not know is an error of
// the check, and a stop of an earlier month's chat files nothing.
func TestTheCheckNamesAStopWithNoProject(t *testing.T) {
	ctx := context.Background()
	c := newChatBudget(t)
	create(t, c.s, kernel.Task{ID: "t-chat-gone-2026-11", Kind: factoryd.KindChat, Status: "running", Repository: "sf/gone", BudgetEUR: 50},
		kernel.Task{ID: "t-chat-linkshort-2026-10", Kind: factoryd.KindChat, Status: "running", Repository: "sf/linkshort", BudgetEUR: 50})
	for _, id := range []string{"t-chat-gone-2026-11", "t-chat-linkshort-2026-10"} {
		record(t, c.s, kernel.Event{Repository: "sf/linkshort", TaskID: id, Kind: factoryd.EventChatBudgetSpent, Detail: map[string]any{"budget_eur": 50.0}})
	}
	if err := c.cards.Check(ctx, nov10); err != nil {
		t.Fatalf("Check = %v; want nil: an unknown project's stop is skipped without error", err)
	}
	if n := issues(c.f, "sf/linkshort"); n != 0 {
		t.Fatalf("issues = %d, want 0", n)
	}
}

// A raise that lands between the loop's read of the chat task and File's
// filing leaves no card at the old budget: File reads the task again.
func TestAStopReadBeforeARaiseFilesNothing(t *testing.T) {
	ctx := context.Background()
	c := newChatBudget(t)
	read := c.chat(t, 60, 0)
	read.BudgetEUR = 50
	if err := c.cards.File(ctx, c.p, read); err != nil {
		t.Fatal(err)
	}
	if open, issues := waiting(t, c.s), issues(c.f, "sf/linkshort"); len(open) != 0 || issues != 0 {
		t.Fatalf("a snapshot at 50 of a chat raised to 60 filed %d cards and %d issues, want none", len(open), issues)
	}
}

// The fund a stop suggests carries the chat's daily rate over the last 7
// days, or the month's days so far when fewer, a day at least, to the
// next UTC month, in whole euros and at least 1.
func TestTheSuggestedFundCarriesTheDailyRateToTheMonthsEnd(t *testing.T) {
	for _, tc := range []struct {
		name   string
		spent7 float64
		now    time.Time
		want   float64
	}{
		{"1 a day, 11 days left", 7, time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC), 11},
		{"under 1 euro", 0.5, time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC), 1},
		{"nothing spent", 0, time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC), 1},
		{"the live stop: 5.47 over 7 days, 3 days 1h20 left", 5.47, time.Date(2026, 10, 28, 22, 40, 0, 0, time.UTC), 3},
		{"day 3: 3 over 2 days, 29 days left", 3, time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC), 44},
		{"6 hours in: 2 over a day, 29.75 days left", 2, time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC), 60},
	} {
		if got := factoryd.SuggestFund(tc.spent7, tc.now); got != tc.want {
			t.Errorf("%s: SuggestFund(%v, %s) = %v, want %v", tc.name, tc.spent7, tc.now, got, tc.want)
		}
	}
}

// The card closes on a raise and on the turn of the month, and each close
// first withdraws the card's live ask with the comment's first sentence as
// a clause.
func TestAChatBudgetCardsCloseWithdrawsItsAskWithTheReason(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		raise  float64
		now    time.Time
		reason string
	}{
		{"a raise", 60, nov10, "the judgment budget is 60.00 EUR for 2026-11: the card closes"},
		{"the month's turn", 50, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "the UTC month 2026-11 ended: the card closes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newChatBudget(t)
			chat := c.chat(t, 50, 49.96)
			if err := c.cards.File(ctx, c.p, chat); err != nil {
				t.Fatal(err)
			}
			open := waiting(t, c.s)
			c.raise(t, tc.raise)
			if err := c.cards.Check(ctx, tc.now); err != nil {
				t.Fatal(err)
			}
			if got := task(t, c.s, open[0].ID); got.Status != "done" {
				t.Fatalf("the card is %s, want done", got.Status)
			}
			withdrawn(t, c.s, open[0].ID, tc.reason, nil)
		})
	}
}

// The check's loop, on the wall clock, files the recorded stop of this
// month's chat task on a tick and ends with its context.
func TestTheChatBudgetLoopChecksEveryTick(t *testing.T) {
	c := newChatBudget(t)
	id := "t-chat-linkshort-" + time.Now().UTC().Format("2006-01")
	create(t, c.s, kernel.Task{ID: id, Kind: factoryd.KindChat, Status: "running", Repository: "sf/linkshort", BudgetEUR: 50})
	record(t, c.s, kernel.Event{Repository: "sf/linkshort", TaskID: id, Kind: factoryd.EventChatBudgetSpent, Detail: map[string]any{"budget_eur": 50.0}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.cards.Loop(ctx, time.Millisecond); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for len(waiting(t, c.s)) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if open := waiting(t, c.s); len(open) != 1 || open[0].Parent != id {
		t.Fatalf("cards after the loop = %+v, want one of %s", open, id)
	}
}

// withdrawn checks that card id has one question_withdrawn row, the
// factory's, with reason and the moments said, and that its case is
// withdrawn with that reason.
func withdrawn(t *testing.T, s *factoryd.PGStore, id, reason string, said kernel.Moments) {
	t.Helper()
	rows := events(t, s, id, factoryd.EventQuestionWithdrawn)
	if len(rows) != 1 {
		t.Fatalf("card %s has %d question_withdrawn rows, want 1: %+v", id, len(rows), rows)
	}
	row := rows[0]
	if row.Actor != factoryd.FactoryDecider || row.Via != factoryd.ViaFactoryd || row.Detail["reason"] != reason {
		t.Fatalf("withdrawn row = %+v, want the factory's with reason %q", row, reason)
	}
	got := factoryd.MomentsOf(row.Detail)
	if len(got) != len(said) {
		t.Fatalf("row moments = %+v, want %+v", got, said)
	}
	for i := range said {
		if !got[i].At.Equal(said[i].At) || got[i].Layout != said[i].Layout {
			t.Fatalf("row moments = %+v, want %+v", got, said)
		}
	}
	caseID, _ := row.Detail["case_id"].(float64)
	c, err := s.CaseByID(context.Background(), int64(caseID))
	if err != nil || c.TaskID != id || c.Status != factoryd.CaseWithdrawn || c.Resolution == nil || c.Resolution.Reason != reason {
		t.Fatalf("the row's case = %+v (%v), want card %s's, withdrawn with %q", c, err, id, reason)
	}
}
