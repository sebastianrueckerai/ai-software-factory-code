package ladder_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A hold waits for a release card that may fail: the successor or the retry
// that carries its work becomes the release, so the hold never waits on a
// dead card, and the hold's end by the old release card ends nothing. A
// card that closes or moves to the human lane drops its hold, the end named
// on its row.
func TestAHoldFollowsItsReleaseCardAndEndsWithTheCard(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	at := time.Date(2026, 11, 17, 10, 15, 0, 0, time.UTC)
	for _, k := range []kernel.Task{
		{ID: "t-pl", Status: "waiting-human", IssueNumber: 1915, Track: policy.TrackPlan},
		{ID: "t-r", Status: "running", IssueNumber: 2062, Source: factoryd.SourcePlan, Parent: "t-pl"},
		{ID: "t-f", Status: "failed", IssueNumber: 2063},
		{ID: "t-q", Status: "queued", IssueNumber: 1960},
		{ID: "t-q2", Status: "queued", IssueNumber: 1961},
		{ID: "t-noissue", Status: "queued"},
	} {
		k.BudgetEUR, k.Repository, k.Kind = 1, demoRepo, "agent"
		if k.Track == "" {
			k.Track = policy.TrackDirect
		}
		if k.Source == "" {
			k.Source = "webhook"
		}
		if err := w.pg.CreateTask(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	releaseOf := func(id string) string {
		t.Helper()
		k, _, err := w.pg.Task(ctx, id)
		if err != nil || k.Hold == nil {
			t.Fatalf("%s holds %+v (%v), want a hold", id, k.Hold, err)
		}
		return k.Hold.Release
	}
	holdColumns := func(id string) int {
		t.Helper()
		var n int
		if err := w.queryRow(`SELECT count(*) FROM tasks WHERE id = $1 AND (hold_at IS NOT NULL OR hold_by <> '' OR hold_reason <> '' OR hold_release IS NOT NULL)`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for id, release := range map[string]string{"t-q": "t-r", "t-q2": "t-f", "t-noissue": ""} {
		if ok, err := w.pg.SetCardHold(ctx, id, kernel.CardHold{Reason: "needs the split " + id, Release: release, By: "sebastian", At: at}); err != nil || !ok {
			t.Fatalf("SetCardHold(%s) = %v, %v", id, ok, err)
		}
	}
	w.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = 't-r'`)
	if err := w.pg.CreateSuccessor(ctx, "t-r", kernel.Task{ID: "t-s", Status: "queued", IssueNumber: 2070, BudgetEUR: 1, Repository: demoRepo, Kind: "agent",
		Track: policy.TrackDirect, Source: factoryd.SourceSuccessor, Parent: "t-pl"}); err != nil {
		t.Fatal(err)
	}
	if got := releaseOf("t-q"); got != "t-s" {
		t.Fatalf("after the successor the hold waits for %q, want t-s", got)
	}
	if ok, err := w.pg.ReplaceCard(ctx, "t-f", "failed", kernel.Task{ID: "t-f2", Status: "queued", BudgetEUR: 1, Repository: demoRepo, Kind: "agent",
		Track: policy.TrackDirect, Source: "webhook"}); err != nil || !ok {
		t.Fatalf("ReplaceCard = %v, %v", ok, err)
	}
	if got := releaseOf("t-q2"); got != "t-f2" {
		t.Fatalf("after the retry the hold waits for %q, want t-f2", got)
	}
	if ended, err := w.pg.EndCardHold(ctx, "t-q", "t-r"); err != nil || ended {
		t.Fatalf("the end by the release the hold moved from = %v, %v; want nothing ended", ended, err)
	}
	if ended, err := w.pg.EndCardHold(ctx, "t-q", "t-s"); err != nil || !ended {
		t.Fatalf("the end by its release = %v, %v; want the hold ended", ended, err)
	}

	if err := w.pg.CloseTask(ctx, "t-q2", []string{"queued"}, "closed", "the human closed it"); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.EndClosed(ctx, "t-q2", []string{"closing"}, "the human closed it"); err != nil {
		t.Fatal(err)
	}
	if _, moved, err := w.pg.CreateHumanCard(ctx, kernel.Task{ID: "t-noissue", Kind: "human", Repository: demoRepo, BudgetEUR: 1, Objective: "x"},
		factoryd.HumanAsk{Q: factoryd.HumanQuestion{Ask: "Which?"}, By: "factoryd", Asker: "webhook", Via: factoryd.ViaFactoryd}); err != nil || !moved {
		t.Fatalf("the move to the human lane = %v, %v", moved, err)
	}
	if n := holdColumns("t-q2") + holdColumns("t-noissue"); n != 0 {
		t.Fatalf("%d cards of the closed and the moved still hold", n)
	}
	var ends []string
	for _, id := range []string{"t-q2", "t-noissue"} {
		for _, e := range w.rows(id, factoryd.EventCardHoldEnded) {
			ends = append(ends, id+" "+e.Actor+" "+e.Detail["reason"].(string)+" "+e.Detail["card_status"].(string))
		}
	}
	want := []string{"t-q2 factoryd needs the split t-q2 closed", "t-noissue factoryd needs the split t-noissue waiting-agent"}
	if !slices.Equal(ends, want) {
		t.Fatalf("the hold-end rows = %q, want %q", ends, want)
	}
}
