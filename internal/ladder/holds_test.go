package ladder_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A hold takes a card a session can still start: the queued cards but an
// admitted one, a running card, a resumed one, a half-filed one, and the
// card waiting on a live dependency; no roll, no ended card, none waiting
// on a dependency that ended.
func TestAHoldTakesTheCardsASessionCanStillStart(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	now := time.Now()
	for _, k := range []kernel.Task{
		{ID: "t-q", Status: "queued", IssueNumber: 1},
		{ID: "t-adm", Status: "queued", IssueNumber: 2},
		{ID: "t-res", Status: "queued", IssueNumber: 3, ResumedAt: &now},
		{ID: "t-run", Status: "running", IssueNumber: 4},
		{ID: "t-roll", Status: "queued", IssueNumber: 5, Source: factoryd.SourceRoll},
		{ID: "t-noissue", Status: "queued"},
		{ID: "t-wd", Status: "waiting-deps", IssueNumber: 6},
		{ID: "t-wd-ended", Status: "waiting-deps", IssueNumber: 7},
		{ID: "t-open", Status: "running", IssueNumber: 8},
		{ID: "t-gone", Status: "closed", IssueNumber: 9, FinishedAt: &now},
	} {
		k.Kind, k.Repository, k.Track = "agent", demoRepo, "direct"
		if err := w.pg.CreateTask(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	// the admitted card's admission is the workflow's own write
	w.exec(`UPDATE tasks SET admitted_at = $1 WHERE id = 't-adm'`, now)
	if err := w.pg.AddTaskDeps(ctx, "t-wd", []string{"t-gone", "t-open"}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.AddTaskDeps(ctx, "t-wd-ended", []string{"t-gone"}); err != nil {
		t.Fatal(err)
	}
	var took []string
	for _, id := range []string{"t-q", "t-adm", "t-res", "t-run", "t-roll", "t-noissue", "t-wd", "t-wd-ended", "t-gone"} {
		ok, err := w.pg.SetCardHold(ctx, id, kernel.CardHold{Reason: "the release is on its way", By: "sebastian"})
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			took = append(took, id)
		}
	}
	if !slices.Equal(took, []string{"t-q", "t-res", "t-run", "t-noissue", "t-wd"}) {
		t.Fatalf("held = %v, want the queued cards but the admitted one, the running and resumed cards, the half-filed one, and the card whose dependency runs", took)
	}
}

// The hold ends by its release card or by a person alone: another card's
// release leaves it, an ended hold ends nothing, and the release card is
// named on the card's row.
func TestAHoldEndsByItsReleaseCardOrAPerson(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	for _, k := range []kernel.Task{
		{ID: "t-held", Status: "waiting-deps", IssueNumber: 60, Kind: "agent", Repository: demoRepo, Track: "direct"},
		{ID: "t-free", Status: "waiting-deps", IssueNumber: 61, Kind: "agent", Repository: demoRepo, Track: "direct"},
		{ID: "t-rel", Status: "running", IssueNumber: 62, Kind: "agent", Repository: demoRepo, Track: "direct"},
	} {
		if err := w.pg.CreateTask(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	for _, dep := range [][2]string{{"t-held", "t-rel"}, {"t-free", "t-rel"}} {
		if err := w.pg.AddTaskDeps(ctx, dep[0], []string{dep[1]}); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := w.pg.SetCardHold(ctx, "t-held", kernel.CardHold{Reason: "x", Release: "t-rel", By: "sebastian"}); err != nil || !ok {
		t.Fatalf("SetCardHold = %v, %v; want the hold taken", ok, err)
	}
	if ok, err := w.pg.SetCardHold(ctx, "t-free", kernel.CardHold{Reason: "x", By: "sebastian"}); err != nil || !ok {
		t.Fatalf("SetCardHold = %v, %v; want the hold taken", ok, err)
	}
	// another card's release leaves the hold
	if ok, err := w.pg.EndCardHold(ctx, "t-held", "t-other"); err != nil || ok {
		t.Fatalf("EndCardHold by another card = %v, %v; want the hold standing", ok, err)
	}
	// its release card ends it
	if ok, err := w.pg.EndCardHold(ctx, "t-held", "t-rel"); err != nil || !ok {
		t.Fatalf("EndCardHold by its release = %v, %v; want the hold ended", ok, err)
	}
	held, _, err := w.pg.Task(ctx, "t-held")
	if err != nil || held.Hold != nil || held.QueueReason != "" {
		t.Fatalf("the card holds %+v (%v), want it free", held.Hold, err)
	}
	// the ended hold ends nothing more
	if ok, err := w.pg.EndCardHold(ctx, "t-held", "t-rel"); err != nil || ok {
		t.Fatalf("the ended hold ended %v (%v), want none", ok, err)
	}
	// a person's release ends a hold with a release card and one without
	if ok, err := w.pg.EndCardHold(ctx, "t-free", ""); err != nil || !ok {
		t.Fatalf("the person's release = %v, %v; want the hold ended", ok, err)
	}
	free, _, err := w.pg.Task(ctx, "t-free")
	if err != nil || free.Hold != nil {
		t.Fatalf("the card holds %+v (%v), want it free", free.Hold, err)
	}
	// a card that is not there holds nothing
	if ok, err := w.pg.EndCardHold(ctx, "t-ghost", ""); err != nil || ok {
		t.Fatalf("EndCardHold of a card that is not there = %v, %v; want no hold", ok, err)
	}
}
