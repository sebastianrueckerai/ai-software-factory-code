package session_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A running session's row is a lease: one runner takes it at a time, the
// attempt that owns it moves its deadline and its pod, and its release
// frees it for the next attempt. Two runners driving one session would
// spend the card's money twice.
func TestALiveSessionIsOneRunnersLease(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line", Repository: repo, Track: "direct"})
	row := factoryd.LiveSession{TaskID: "t1", SessionID: "s-1", Namespace: "factory-agents-t1", Pod: "worker-s-1",
		MessageToken: "mt", Owner: "own-1", Activity: "w1/a1", StartedAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(time.Hour)}
	if err := w.pg.PutLiveSession(ctx, row); err != nil {
		t.Fatalf("PutLiveSession: %v", err)
	}

	// the owner's takeover by another runner fails while it holds the row
	if taken, err := w.pg.TakeLiveSession(ctx, "t1", "own-2", "own-3"); err != nil || taken {
		t.Fatalf("a foreign takeover of a held row: taken=%v err=%v", taken, err)
	}

	// the owner moves its deadline alone; a foreign write is refused
	if err := w.pg.SetLiveSessionDeadline(ctx, "t1", "own-1", time.Now().UTC().Add(2*time.Hour), 30*time.Minute, 4); err != nil {
		t.Fatalf("the owner's deadline move: %v", err)
	}
	// a foreign deadline move is a no-op, not an error: the row keeps the
	// owner's values
	if err := w.pg.SetLiveSessionDeadline(ctx, "t1", "own-9", time.Now().UTC().Add(3*time.Hour), 0, 0); err != nil {
		t.Fatalf("a foreign deadline move: %v", err)
	}
	got, ok, err := w.pg.LiveSession(ctx, "t1")
	if err != nil || !ok {
		t.Fatalf("LiveSession: ok=%v err=%v", ok, err)
	}
	if got.Owner != "own-1" || got.TimeAdded == nil || *got.TimeAdded != 30*time.Minute || got.BudgetEUR == nil || *got.BudgetEUR != 4 {
		t.Fatalf("row = %+v, want the owner's deadline move", got)
	}

	// the takeover succeeds when the attempt it names gave the row up:
	// a retry that reattaches takes the row over
	if taken, err := w.pg.TakeLiveSession(ctx, "t1", "own-1", "own-2"); err != nil || !taken {
		t.Fatalf("the named takeover: taken=%v err=%v", taken, err)
	}
	if err := w.pg.SetLiveSessionPod(ctx, "t1", "own-2", "uid-2", "sf-2", "boot-2", time.Now().UTC(), time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatalf("the new owner's pod write: %v", err)
	}

	// the release frees the row: the next attempt takes it from nothing
	if released, err := w.pg.ReleaseLiveSession(ctx, "t1", "own-2"); err != nil || !released {
		t.Fatalf("the owner's release: released=%v err=%v", released, err)
	}
	if err := w.pg.PutLiveSession(ctx, factoryd.LiveSession{TaskID: "t1", SessionID: "s-2", Namespace: "factory-agents-t1",
		Pod: "worker-s-2", MessageToken: "mt2", Owner: "own-4", Activity: "w1/a1",
		StartedAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(time.Hour)}); err != nil {
		t.Fatalf("the next attempt's row: %v", err)
	}

	// a stopping session's mark moves alone with its owner
	if err := w.pg.SetLiveSessionStopping(ctx, "t1", "own-4", time.Now().UTC()); err != nil {
		t.Fatalf("the stopping mark: %v", err)
	}
	got, _, _ = w.pg.LiveSession(ctx, "t1")
	if got.StoppingAt == nil {
		t.Fatal("the stopping mark was not stored")
	}
	if err := w.pg.DeleteLiveSession(ctx, "t1"); err != nil {
		t.Fatalf("DeleteLiveSession: %v", err)
	}
	if _, ok, _ := w.pg.LiveSession(ctx, "t1"); ok {
		t.Fatal("the deleted row is still there")
	}
}
