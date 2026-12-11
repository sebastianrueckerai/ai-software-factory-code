package factoryd

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A human card never exists without its ask row: its row and its
// question_asked row land in one store transaction, so a failing one leaves
// neither, the issue of a person is left as it is, and the site's own retry
// files the card whole. The store's failing transaction is a failing ask
// write (fakeStore.recordFails), which the fake undoes as Postgres rolls back.

func noHumanCard(t *testing.T, store *fakeStore, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "the store is down") {
		t.Fatalf("err = %v, want the failed transaction's error", err)
	}
	for id, tk := range store.tasks {
		t.Fatalf("task %s (%s) stands after a failed transaction, want no card row", id, tk.Status)
	}
	for _, e := range store.events {
		if e.Kind == EventQuestionAsked {
			t.Fatalf("ask row %+v stands after a failed transaction", e)
		}
	}
}

func oneHumanCardWithItsAsk(t *testing.T, store *fakeStore, status string) Task {
	t.Helper()
	var cards []Task
	for _, tk := range store.tasks {
		cards = append(cards, tk)
	}
	asks := 0
	for _, e := range store.events {
		if e.Kind == EventQuestionAsked {
			asks++
		}
	}
	if len(cards) != 1 || cards[0].Status != status || asks != 1 {
		t.Fatalf("cards %+v and %d ask rows, want one %s card with its one ask", cards, asks, status)
	}
	return cards[0]
}

// EscalateToHuman of a card that asks at once, the chat's: the filing's
// retry runs it again. The issue the failed attempt filed stays open for the
// retry to take on.
func TestEscalateToHumanFilesNoCardWhenItsTransactionFails(t *testing.T) {
	f := &chainForgejo{}
	store := newFakeStore()
	store.recordFails = map[string]int{EventQuestionAsked: 1}
	q := HumanQuestion{Ask: "Handle it?", Why: "w", Info: "i"}
	_, err := EscalateToHuman(context.Background(), store, f.srv(t), Repo{Owner: "sf", Name: "r"}, q, "sebastian", Task{Source: SourceChat})
	noHumanCard(t, store, err)
	if len(f.issues) != 1 || len(f.closed) != 0 {
		t.Fatalf("issues %d, closed %q; want the one issue left open", len(f.issues), f.closed)
	}
	title, _, _ := strings.Cut(f.issues[0], "\n\n")
	f.open = map[string][]map[string]any{"sf/r": {{"number": 31, "title": title, "user": map[string]any{"login": "factory-agent"}}}}
	if _, err := EscalateToHuman(context.Background(), store, f.srv(t), Repo{Owner: "sf", Name: "r"}, q, "sebastian", Task{Source: SourceChat}); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if card := oneHumanCardWithItsAsk(t, store, "waiting-human"); len(f.issues) != 1 || card.IssueNumber != 31 {
		t.Fatalf("issues %d, card %+v; want the retry on the one open issue #31", len(f.issues), card)
	}
}

// fileHumanTask, the month cap's and the routine's card: the check that
// files it runs again on its next pass. The issue the failed attempt filed
// stays open, and the retry takes it on.
func TestFileHumanTaskFilesNoCardWhenItsTransactionFails(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	alarm, fj := monthAlarm(t, store, 50)
	store.recordFails = map[string]int{EventQuestionAsked: 1}
	q := HumanQuestion{Ask: "Raise the cap?", Why: "the cap is reached", Info: "a raise is a commit"}
	file := func() error {
		_, _, err := fileHumanTask(ctx, store, alarm.Forgejo, nil, alarm.Repo, q, nil, Task{ID: "t-1", Kind: "human", Source: SourceMonthCap}, "")
		return err
	}
	noHumanCard(t, store, file())
	if err := file(); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if card := oneHumanCardWithItsAsk(t, store, "waiting-human"); len(fj.issues) != 1 || card.IssueNumber == 0 {
		t.Fatalf("issues %d, card %+v; want the stranded issue taken on, not filed again", len(fj.issues), card)
	}
}

// A failed card write leaves the human card's issue open, and the retry,
// which has a new task id, takes it on: one open issue, held by the new card.
func TestHumanCardRetryAfterStoreFailureKeepsOneOpenIssue(t *testing.T) {
	q := HumanQuestion{Ask: "Raise the cap?", Why: "the cap is reached", Info: "a raise is a commit"}
	callers := map[string]func(ctx context.Context, store *fakeStore, alarm *MonthAlarm, id string) error{
		"fileHumanTask": func(ctx context.Context, store *fakeStore, alarm *MonthAlarm, id string) error {
			_, _, err := fileHumanTask(ctx, store, alarm.Forgejo, nil, alarm.Repo, q, nil, Task{ID: id, Kind: "human", Source: SourceMonthCap}, "")
			return err
		},
		"EscalateToHumanWith": func(ctx context.Context, store *fakeStore, alarm *MonthAlarm, id string) error {
			_, err := EscalateToHumanWith(ctx, store, alarm.Forgejo, alarm.Repo, q, "factoryd", Task{ID: id, Source: SourceMonthCap}, nil)
			return err
		},
	}
	for name, file := range callers {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := newFakeStore()
			alarm, fj := monthAlarm(t, store, 50)
			store.recordFails = map[string]int{EventQuestionAsked: 1}
			noHumanCard(t, store, file(ctx, store, alarm, "t-1"))
			if len(fj.issues) != 1 || len(fj.closed) != 0 {
				t.Fatalf("after the failure: issues %d, closed %v; want one issue, open", len(fj.issues), fj.closed)
			}
			if err := file(ctx, store, alarm, "t-2"); err != nil {
				t.Fatalf("the retry: %v", err)
			}
			card := oneHumanCardWithItsAsk(t, store, "waiting-human")
			if card.ID != "t-2" || card.IssueNumber != 41 || len(fj.issues) != 1 || len(fj.closed) != 0 {
				t.Fatalf("card %+v, issues %d, closed %v; want t-2 on the one open issue #41", card, len(fj.issues), fj.closed)
			}
		})
	}
}

// A plan's human card files its issue first, and the card and its ask land with the
// issue's number. After a failed transaction the retry takes on the issue the failed
// attempt filed, by the card's marker.
func TestPlanHumanCardFilesNoCardWhenItsTransactionFails(t *testing.T) {
	ctx := context.Background()
	r, store, _, fj := newPlanRunner(t, testPlan())
	pinned := fixtureVersion(t)
	r.cfg.Policy = func() policy.Version { return pinned }
	p := testPlan()
	p.Cards = p.Cards[:1]
	p.Cards[0].Directories = []string{".github/workflows"}
	plan, repo, err := r.task(ctx, "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	store.recordFails = map[string]int{EventQuestionAsked: 1}
	base := len(fj.issues)
	if _, err := r.fileChildren(ctx, plan, repo, pinned, "spec", "plan #1", p, FactoryDecider, true, 1, "", nil); err == nil {
		t.Fatal("fileChildren succeeded, want the failed transaction's error")
	}
	if cards := cardsByKey(t, store); len(cards) != 0 || len(fj.issues) != base+1 {
		t.Fatalf("cards %+v, issues %d; want no card row and the card's issue filed", cards, len(fj.issues)-base)
	}
	if _, err := r.fileChildren(ctx, plan, repo, pinned, "spec", "plan #1", p, FactoryDecider, true, 1, "", nil); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	card := cardsByKey(t, store)[p.Cards[0].Key]
	var asks []Event
	for _, e := range store.events {
		if e.TaskID == card.ID && e.Kind == EventQuestionAsked {
			asks = append(asks, e)
		}
	}
	if card.Kind != "human" || card.Status != "waiting-agent" || card.IssueNumber == 0 || len(asks) != 1 || len(fj.issues) != base+1 {
		t.Fatalf("card %+v, asks %+v, %d issues; want one human card with its ask on its one issue", card, asks, len(fj.issues)-base)
	}
	if asks[0].IssueNumber != card.IssueNumber {
		t.Fatalf("the ask row is on #%d, want the card's #%d", asks[0].IssueNumber, card.IssueNumber)
	}
}
