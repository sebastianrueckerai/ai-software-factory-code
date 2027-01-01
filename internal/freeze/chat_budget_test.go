package freeze_test

import (
	"context"

	"reflect"
	"slices"

	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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
	s := factorydtest.Store(t, "freeze")
	f, fj := newForge(t, "sf/linkshort")
	projects(t, s, "linkshort")
	return &chatBudget{s: s, f: f, cards: &factoryd.ChatBudgetCards{Store: s, Forgejo: fj, Timeline: timeline(t, s)},
		p: kernel.Project{Name: "linkshort", Repository: "sf/linkshort"}}
}

// chat stores the running chat task of November at budget and spent.
func (c *chatBudget) chat(t *testing.T, budget, spent float64) kernel.Task {
	t.Helper()
	chat := kernel.Task{ID: chatID, Kind: kernel.KindChat, Status: "running", Repository: "sf/linkshort", BudgetEUR: budget, SpentEUR: spent}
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
	if len(open) != 1 || open[0].Source != kernel.SourceChatBudget || open[0].Kind != "human" || open[0].Parent != chatID || open[0].BudgetEUR != 50 ||
		open[0].Repository != "sf/linkshort" || open[0].IssueNumber != 1 {
		t.Fatalf("cards = %+v, want one human card of the chat task at 50 on sf/linkshort#1", open)
	}
	if n := issues(c.f, "sf/linkshort"); n != 1 {
		t.Fatalf("issues on sf/linkshort = %d, want 1", n)
	}
	want := cases.HumanQuestion{
		Ask: "The chat's budget for November is spent. Add money to it?",
		Why: "Until it is raised, the project agent judges no stopped card, so every stop comes to you.",
		Info: "The project spent 49.96 EUR of the chat's budget of 50.00 EUR in 2026-11. The budget pays the chat and the judgment of stopped cards. " +
			"Until it is raised or the UTC month turns, no stopped card is judged, so every stop comes to Needs you.\n\nAdd money to the chat raises it here, and so does Fund and go on in the chat thread that hit the stop. Only a human who approves the project can do either. The raise ends this card.",
		Choices:  []cases.QuestionChoice{{Value: cases.AnswerFundChat, Label: "Add money to the chat"}, {Value: cases.AnswerPark, Label: "Not now"}, {Value: cases.ActClose, Label: "End the card"}},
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
