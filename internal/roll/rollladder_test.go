package roll_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// rtFailedAttempts files n roll tasks of one commit as the ladder leaves
// them: the older ones failed before, the newest the request's task, which
// fails with the next poll.
func (w *rtWorld) rtFailedAttempts(sha string, n int) []string {
	w.t.Helper()
	ctx := context.Background()
	var ids []string
	for i := 0; i < n; i++ {
		id := "t-fail-" + sha + string(rune('a'+i))
		is := w.f.AddIssue(rtCode, w.f.BotUser, "Deploy the new images factoryd", "body")
		if err := w.store.CreateTask(ctx, kernel.Task{ID: id, IssueNumber: is.Number, Repository: rtCode, Kind: "agent", Track: "direct", Source: factoryd.SourceRoll, Status: "running", Objective: "roll"}); err != nil {
			w.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	last, older := ids[n-1], ids[:n-1]
	w.rtReq(sha, 1, factoryd.RollOpened, last)
	for _, id := range older {
		w.rtSetStatus(id, "failed")
	}
	if _, err := w.store.DB().ExecContext(ctx, `UPDATE roll_requests SET failed_tasks = $2, summary = 'roll abc: factoryd' WHERE sha = $1`, sha, older); err != nil {
		w.t.Fatal(err)
	}
	w.rtSetStatus(last, "failed")
	return ids
}

func (w *rtWorld) rtCards(source string) []kernel.Task {
	w.t.Helper()
	rows, err := w.store.DB().QueryContext(context.Background(), `SELECT id FROM tasks WHERE source = $1 ORDER BY created_at, id`, source)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []kernel.Task
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			w.t.Fatal(err)
		}
		t, _, err := w.store.Task(context.Background(), id)
		if err != nil {
			w.t.Fatal(err)
		}
		out = append(out, t)
	}
	return out
}

// Three failed attempts since the last merged roll end the ladder: one human
// card asks, naming each failed attempt with its card, and a further poll
// files no second one while it stands.
func TestThreeFailedRollsFileOneCardThatNamesEachAttempt(t *testing.T) {
	w := newRtWorld(t)
	ids := w.rtFailedAttempts("aaaaaaa1", 3)
	w.polls(2)
	cards := w.rtCards(factoryd.SourceRollFailed)
	if len(cards) != 1 {
		t.Fatalf("%d roll-failed cards, want one\nlog: %s", len(cards), w.logged())
	}
	c := cards[0]
	if c.Kind != "human" || !strings.Contains(c.Objective, "3 rolls failed since the last one merged") {
		t.Fatalf("card = %+v", c)
	}
	for _, id := range ids {
		task, _, _ := w.store.Task(context.Background(), id)
		if !strings.Contains(c.Objective, "(card #"+strconv.FormatInt(task.IssueNumber, 10)+")") {
			t.Fatalf("the question does not name card #%d:\n%s", task.IssueNumber, c.Objective)
		}
	}
	if !strings.Contains(c.Objective, "Try the roll again") {
		t.Fatalf("the question offers no retry:\n%s", c.Objective)
	}
}

// Two failed attempts are under the bound: the roller retries on its own and
// files no card.
func TestTwoFailedRollsFileNoCard(t *testing.T) {
	w := newRtWorld(t)
	w.rtFailedAttempts("aaaaaaa2", 2)
	w.polls(2)
	if cards := w.rtCards(factoryd.SourceRollFailed); len(cards) != 0 {
		t.Fatalf("a card at two failures: %+v", cards)
	}
}

// The card's Retry the roll resets the ladder: the failed requests go, the
// card's issue closes, and the roller counts from nothing again.
func TestRetryRollForgetsTheFailedAttemptsAndClosesTheCard(t *testing.T) {
	w := newRtWorld(t)
	w.rtFailedAttempts("aaaaaaa3", 3)
	w.polls(1)
	card := w.rtCards(factoryd.SourceRollFailed)[0]
	if err := factoryd.RetryRoll(context.Background(), w.store.PGStore, w.fj, card); err != nil {
		t.Fatal(err)
	}
	failed, err := w.store.FailedRolls(context.Background(), rtCode)
	if err != nil || len(failed) != 0 {
		t.Fatalf("FailedRolls after the retry = %+v, %v", failed, err)
	}
	if seen, _ := w.store.RollRequestSeen(context.Background(), "aaaaaaa3"); seen {
		t.Fatal("the failed commit's request stayed")
	}
	events, err := w.store.IntakeEvents(context.Background(), card.ID)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	for _, e := range events {
		closed = closed || e.Kind == factoryd.IntakeFactoryClosed && strings.Contains(e.Body, "Try the roll again")
	}
	if !closed {
		t.Fatalf("the card was not closed by the factory: %+v", events)
	}
}

// A roll that merged takes the reason from the cards before it: the failed
// roll card and the roll's own failed card close with a comment naming it.
func TestAMergedRollClosesTheCardsItRetires(t *testing.T) {
	w := newRtWorld(t)
	ids := w.rtFailedAttempts("aaaaaaa4", 3)
	w.polls(1)
	ask := w.rtCards(factoryd.SourceRollFailed)[0]
	w.f.Edit(func() {})
	is := w.f.AddIssue(rtCode, w.f.BotUser, "Deploy the new images gateway", "body")
	ctx := context.Background()
	if err := w.store.CreateTask(ctx, kernel.Task{ID: "t-good", IssueNumber: is.Number, Repository: rtCode, Kind: "agent", Track: "direct", Source: factoryd.SourceRoll, Status: "running", Objective: "roll"}); err != nil {
		t.Fatal(err)
	}
	w.rtReq("bbbbbbb4", 9, factoryd.RollOpened, "t-good")
	if err := w.store.MarkRollsCommitted(ctx, "t-good", []string{"bbbbbbb4"}, "h"); err != nil {
		t.Fatal(err)
	}
	w.rtSetStatus("t-good", "done")
	w.polls(2)
	for _, id := range append(ids, ask.ID) {
		events, err := w.store.IntakeEvents(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		closed := false
		for _, e := range events {
			closed = closed || e.Kind == factoryd.IntakeFactoryClosed && strings.Contains(e.Body, "merged after this card")
		}
		if !closed {
			t.Errorf("card %s was not retired: %+v\nlog: %s", id, events, w.logged())
		}
	}
}
