package session_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// A human's drop of an extra promise on the plan's card reaches the card
// whose gate opened its test: the card's next session's brief push names
// the test's path, for the worker to remove from the clone, and no longer
// carries the test as an opened proof. A promise dropped before any gate
// opened its test stays blind: its path is named nowhere; nor is a dropped
// test's path that a kept promise's test still holds.
func TestAHumansDropOfAnOpenedPromiseReachesTheCardsNextSession(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.task(kernel.Task{ID: "p1", Kind: "agent", Track: policy.TrackPlan, Status: "done", Objective: "size the doors", Repository: repo, SHA: "abc123", BudgetEUR: 5})
	if _, err := w.pg.AddPlanRevision(ctx, "p1", mustJSON(t, plans.Plan{}), "sha1"); err != nil {
		t.Fatal(err)
	}
	w.task(kernel.Task{ID: "t1", Kind: "agent", Track: policy.TrackDirect, Status: "running", Objective: "the stage's last card", Repository: repo, SHA: "abc123",
		BudgetEUR: 2, Source: kernel.SourcePlan, Parent: "p1", PlanKey: "integ"})
	row := func(idx int, id string) gateresults.PlanProof {
		return gateresults.PlanProof{Idx: idx, Round: 1, Origin: gateresults.ProofOriginHoldout, ID: id, Claim: id + " holds", State: gateresults.ProofOkayed,
			Path: "proofs/" + id + "/" + id + "_test.go", Suite: "./proofs/" + id, Name: "TestIt", Code: "package " + id}
	}
	shared := row(3, "door_lock")
	shared.Path = "proofs/door/door_test.go"
	kept := row(4, "door_bolt")
	kept.Path = shared.Path
	rows := []gateresults.PlanProof{row(1, "key_log"), row(2, "door_size"), shared, kept}
	if _, err := w.pg.PutPlanProofs(ctx, "p1", 1, rows); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.FilePlanProofs(ctx, "p1", rows); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.StorePlanProofs(ctx, "p1", []int{1, 2, 3, 4}); err != nil {
		t.Fatal(err)
	}
	for _, pp := range []gateresults.PlanProof{rows[0], shared} {
		if _, err := w.pg.OpenPlanProof(ctx, "p1", pp.Idx); err != nil {
			t.Fatal(err)
		}
		(&factoryd.Timeline{Objects: w.s3}).RecordEvent(ctx, "t1", kernel.EventProofOpened, map[string]any{"criterion": pp.ID, "path": pp.Path})
	}
	for idx := 1; idx <= 3; idx++ {
		if err := factoryd.DecideHoldout(ctx, w.pg, "p1", 1, idx, "drop", "the stage's cards cannot build it", true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, resultLine(true, "the worker asks for nothing")); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	push := briefPush(t, w)
	if want := []harness.ProofFile{{Path: "proofs/key_log/key_log_test.go", Content: "package key_log"}}; !slices.Equal(push.Dropped, want) || len(push.Proofs) != 0 {
		t.Fatalf("the brief push names dropped %q and opened %d; want the opened promise's test alone and no opened proof", push.Dropped, len(push.Proofs))
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
