package factoryd

import (
	"context"
	"testing"
	"time"
)

// The heal pass leaves a freeze card's recorded close to the watcher. The watcher finishes that close in
// its own pass, where no reopen runs beside it.
func TestHealLeavesAFreezeCardsCloseToTheWatcher(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	forgejo, fj := newAlertForgejo(t)
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	card := Task{ID: "fz", Kind: "human", Status: "done", Repository: "sf/acme", Source: SourceFreezeCard, IssueNumber: 1}
	store.tasks[card.ID] = card
	if id, err := store.InsertIntakeEvent(ctx, IntakeEvent{TaskID: card.ID, Kind: IntakeFactoryClosed, Author: FactoryDecider, CommentID: 1, Body: "factoryd: closed"}); err != nil || id == 0 {
		t.Fatalf("the close's record = %d, %v", id, err)
	}
	now = now.Add(3 * time.Minute)
	in := &Intake{Store: store, Forgejo: forgejo, Workflows: &fakeWorkflows{}, BotUser: "factory-agent"}
	if err := in.HealFactoryCloses(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.closed) != 0 || len(fj.comments) != 0 || store.confirmedCloses[[2]any{"fz", int64(1)}] {
		t.Fatalf("the heal pass closed %v with the comments %q, confirmed %v; want it to leave the freeze card's close", fj.closed, fj.comments, store.confirmedCloses)
	}
}
