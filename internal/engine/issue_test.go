package engine_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A re-filed issue can hold a final and a live card: the issue reads as the live card, and
// once both are final as the newest, so a webhook for the issue reaches the card that works.
func TestAnIssueReadsAsItsLiveCardThenItsNewest(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	at := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	// the final card first: the store refuses a card on an issue a live card holds
	for _, c := range []struct {
		id, status string
		created    time.Time
	}{{"t-old", "done", at}, {"t-live", "in-review", at.Add(time.Hour)}} {
		if err := s.CreateTask(ctx, factoryd.Task{ID: c.id, Repository: repo, Kind: "agent", Track: "direct", Status: c.status, Objective: "b", IssueNumber: 7, CreatedAt: c.created}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(step, want string) {
		t.Helper()
		if got, ok, err := s.TaskByIssue(ctx, repo, 7); err != nil || !ok || got.ID != want {
			t.Fatalf("%s: the issue reads as %q ok %v (%v), want %q", step, got.ID, ok, err, want)
		}
	}
	read("a final and a live card", "t-live")
	if err := s.TransitionTask(ctx, "t-live", []string{"in-review"}, "done"); err != nil {
		t.Fatal(err)
	}
	read("two final cards", "t-live")
}

// A card ends closed through EndClosed alone, which stores why: a plain transition to
// closed is refused and leaves the card, and an end from a status the card is not in is
// not found.
func TestACardEndsClosedWithItsReasonOrNotAtAll(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.CreateTask(ctx, factoryd.Task{ID: "t-a", Repository: repo, Kind: "agent", Track: "direct", Status: "failed", Objective: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionTask(ctx, "t-a", []string{"failed"}, "closed"); err == nil {
		t.Fatal("a plain transition moved the card to closed")
	}
	if err := s.EndClosed(ctx, "t-a", []string{"running"}, "closed by sebastian"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an end from running = %v, want not found", err)
	}
	if got, _, _ := s.Task(ctx, "t-a"); got.Status != "failed" || got.ClosingReason != "" {
		t.Fatalf("after the refusals the card is %s for %q, want failed for none", got.Status, got.ClosingReason)
	}
	if err := s.EndClosed(ctx, "t-a", []string{"failed"}, "closed in Forgejo by alice"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t-a"); got.Status != "closed" || got.ClosingReason != "closed in Forgejo by alice" || got.FinishedAt == nil {
		t.Fatalf("the card is %s for %q, finished %v; want closed for the close in Forgejo, finished", got.Status, got.ClosingReason, got.FinishedAt)
	}
}

// A reset starts a card's counters over: its attempts, agent time and raised sessions
// and time go to zero, so a re-run card is not refused for sessions it spent before.
func TestAResetStartsACardsCountersOver(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.CreateTask(ctx, factoryd.Task{ID: "t1", Kind: "agent", Status: "running", Objective: "x", Repository: repo, Track: "direct",
		Usage: factoryd.TaskUsage{RaisedSessions: 1, RaisedTime: time.Hour}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTaskUsage(ctx, "t1", factoryd.TaskUsage{AgentTime: time.Minute, Attempts: 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.ResetTaskUsage(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.Task(ctx, "t1"); err != nil || got.Usage != (factoryd.TaskUsage{}) {
		t.Fatalf("usage after the reset = %+v, %v; want every counter at zero", got.Usage, err)
	}
}
