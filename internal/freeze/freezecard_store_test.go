package freeze_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func freezeAsk(info string) factoryd.HumanAsk {
	q := factoryd.FreezeQuestion(factoryd.FreezeEvent{Class: "big"}, 0, time.Time{}, time.Time{})
	q.Info = info
	return factoryd.HumanAsk{Q: q, By: "factoryd", Asker: factoryd.SourceFreezeCard, Via: factoryd.ViaFactoryd}
}

// A freeze card's face, its ask, its close and its reopen are each one write: a refused
// ask leaves the face the human reads as it was, a close of a card that is not waiting,
// not a freeze card or already in a human's close writes nothing, and a card of another
// source is never touched.
func TestAFreezeCardsFaceAskAndCloseAreEachOneWrite(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	cards := map[string]factoryd.Task{}
	for i, tk := range []factoryd.Task{
		{ID: "fz", Status: "waiting-human", Source: factoryd.SourceFreezeCard},
		{ID: "fz-human", Status: "waiting-human", Source: factoryd.SourceFreezeCard},
		{ID: "fz-done", Status: "done", Source: factoryd.SourceFreezeCard},
		{ID: "hu", Status: "waiting-human", Source: "chat"},
	} {
		tk.Kind, tk.Track, tk.Repository, tk.IssueNumber, tk.Objective = "human", policy.TrackDirect, "sf/acme", int64(i+1), "the first face"
		if err := s.CreateTask(ctx, tk); err != nil {
			t.Fatal(err)
		}
		cards[tk.ID] = tk
	}
	state := func(id string) (face string, asks int, status string) {
		t.Helper()
		card, ok, err := s.Task(ctx, id)
		if err != nil || !ok {
			t.Fatalf("card %s = %v, %v", id, ok, err)
		}
		if err := s.DB().QueryRowContext(ctx, `SELECT count(*) FROM events WHERE task_id = $1 AND kind = $2`, id, factoryd.EventQuestionAsked).Scan(&asks); err != nil {
			t.Fatal(err)
		}
		return card.Objective, asks, card.Status
	}

	if err := s.AskFreezeCard(ctx, cards["fz"], "the second face", factoryd.HumanAsk{Asker: factoryd.SourceFreezeCard, Via: factoryd.ViaFactoryd}); err == nil {
		t.Fatal("an ask naming no question was taken")
	}
	if face, asks, _ := state("fz"); face != "the first face" || asks != 0 {
		t.Fatalf("after the refused ask the card reads %q with %d asks; want the first face and none", face, asks)
	}
	if err := s.AskFreezeCard(ctx, cards["fz"], "the second face", freezeAsk("what the second face says")); err != nil {
		t.Fatal(err)
	}
	if face, asks, _ := state("fz"); face != "the second face" || asks != 1 {
		t.Fatalf("after the ask the card reads %q with %d asks; want the second face and one ask", face, asks)
	}
	if open, err := s.OpenCasesOf(ctx, "fz"); err != nil || len(open) != 1 || open[0].Status != factoryd.CaseAtHuman {
		t.Fatalf("live cases %+v, %v; want one case at the human", open, err)
	}
	if err := s.FaceFreezeCard(ctx, "fz", "the third face", "what the third face says", nil); err != nil {
		t.Fatal(err)
	}
	if face, asks, _ := state("fz"); face != "the third face" || asks != 1 {
		t.Fatalf("after the new face the card reads %q with %d asks; want the third face and no second ask", face, asks)
	}
	if err := s.FaceFreezeCard(ctx, "hu", "the second face", "x", nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a face on a card of another source = %v, want ErrNotFound", err)
	}
	if err := s.AskFreezeCard(ctx, cards["hu"], "the second face", freezeAsk("x")); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an ask on a card of another source = %v, want ErrNotFound", err)
	}
	if face, asks, _ := state("hu"); face != "the first face" || asks != 0 {
		t.Fatalf("the other card reads %q with %d asks; want it untouched", face, asks)
	}

	for _, id := range []string{"fz-done", "hu"} {
		if moved, err := s.EndFreezeCard(ctx, cards[id], "the pressed face", "factoryd: closed", nil); err != nil || moved {
			t.Fatalf("a close of %s = %v, %v; want nothing written", id, moved, err)
		}
		if face, _, status := state(id); face != "the first face" || status != cards[id].Status {
			t.Fatalf("%s reads %q, %s after the refused close; want it as it was", id, face, status)
		}
	}
	if _, err := s.InsertIntakeEvent(ctx, factoryd.IntakeEvent{TaskID: "fz-human", Kind: factoryd.IntakeFactoryClosed, Author: "factoryd", CommentID: 2, Body: "sebastian closed this card."}); err != nil {
		t.Fatal(err)
	}
	if moved, err := s.EndFreezeCard(ctx, cards["fz-human"], "the pressed face", "factoryd: the press", nil); err != nil || moved {
		t.Fatalf("a close over a human's close in flight = %v, %v; want it left to that close", moved, err)
	}
	if face, _, status := state("fz-human"); face != "the first face" || status != "waiting-human" {
		t.Fatalf("the card reads %q, %s; want it as it was", face, status)
	}

	if moved, err := s.EndFreezeCard(ctx, cards["fz"], "the pressed face", "factoryd: the press", nil); err != nil || !moved {
		t.Fatalf("the press's close = %v, %v; want it taken", moved, err)
	}
	if face, _, status := state("fz"); face != "the pressed face" || status != "done" {
		t.Fatalf("the card reads %q, %s; want done under the pressed face", face, status)
	}
	if moved, err := s.EndFreezeCard(ctx, cards["fz"], "another face", "factoryd: again", nil); err != nil || moved {
		t.Fatalf("a second close = %v, %v; want false", moved, err)
	}
	if _, err := s.ReopenFreezeCard(ctx, cards["fz-human"], "the face again", "factoryd: re-armed", freezeAsk("again")); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a reopen of a waiting card = %v, want ErrNotFound", err)
	}
	if _, err := s.ReopenFreezeCard(ctx, cards["fz"], "the face again", "factoryd: re-armed", factoryd.HumanAsk{}); err == nil {
		t.Fatal("a reopen with an ask naming no question was taken")
	}
	if face, _, status := state("fz"); face != "the pressed face" || status != "done" {
		t.Fatalf("the card reads %q, %s after the refused reopen; want it as it was", face, status)
	}
	if owed, err := s.OwedFreezeReopens(ctx); err != nil || len(owed) != 0 {
		t.Fatalf("owed reopens %+v, %v; want none from the refusals", owed, err)
	}
	if _, err := s.ReopenFreezeCard(ctx, cards["fz"], "the face again", "factoryd: re-armed", freezeAsk("again")); err != nil {
		t.Fatal(err)
	}
	if face, _, status := state("fz"); face != "the face again" || status != "waiting-human" {
		t.Fatalf("the card reads %q, %s after the reopen; want it waiting under the new face", face, status)
	}
	if owed, err := s.OwedFreezeReopens(ctx); err != nil || len(owed) != 1 {
		t.Fatalf("owed reopens %+v, %v; want the one the reopen owes Forgejo", owed, err)
	}
}
