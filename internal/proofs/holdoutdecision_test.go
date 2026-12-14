package proofs_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// holdoutRig is a plan task waiting for answers, revision 1 filed.
func holdoutRig(t *testing.T) (*rig, string) {
	t.Helper()
	r := newRig(t, false)
	ctx := context.Background()
	id := "t-plan-" + r.task
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Track: policy.TrackPlan, Status: "waiting-human", Repository: repoFull}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(ctx, id, json.RawMessage(`{"summary":"s"}`), "sha1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.OpenApproval(ctx, factoryd.ApprovalRequest{Kind: factoryd.ApprovalPlan, TaskID: id}); err != nil {
		t.Fatal(err)
	}
	return r, id
}

func proposed(round int) []factoryd.PlanProof {
	return []factoryd.PlanProof{{Idx: 1, Round: round, ID: "door_state", Origin: factoryd.ProofOriginHoldout, State: factoryd.ProofProposed}}
}

func stateOf(t *testing.T, r *rig, id string) string {
	t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), id)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
	return rows[0].State
}

func confirm(t *testing.T, r *rig, id string, revision int, decision, text string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := r.pg.PutPlanConfirmation(ctx, id, revision, factoryd.PlanQuestion{Text: "Confirm the plan?"}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.AnswerPlanQuestion(ctx, id, revision, 1, decision, text, "sebastian"); err != nil {
		t.Fatal(err)
	}
}

func TestAHoldoutClickOnATaskWithNoPlanWaitingIsRefused(t *testing.T) {
	r := newRig(t, false)
	err := factoryd.DecideHoldout(context.Background(), r.pg, r.task, 1, 1, "okay", "sebastian")
	if err == nil || err.Error() != "task "+r.task+" has no plan waiting for answers" {
		t.Fatalf("err = %v", err)
	}
}

func TestAHoldoutClickOnAnOlderRoundIsStale(t *testing.T) {
	r, id := holdoutRig(t)
	err := factoryd.DecideHoldout(context.Background(), r.pg, id, 2, 1, "okay", "sebastian")
	var stale factoryd.ErrStalePlan
	if !errors.As(err, &stale) || stale.Newest != 1 || err.Error() != "the plan changed to revision 1; reload" {
		t.Fatalf("err = %v", err)
	}
}

func TestAHoldoutClickAfterTheConfirmationIsAnsweredIsRefused(t *testing.T) {
	for _, c := range []struct{ name, decision, text string }{
		{"confirmed", factoryd.DecisionConfirm, ""},
		{"revised", factoryd.DecisionRevise, "keep the slate clean"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, id := holdoutRig(t)
			confirm(t, r, id, 1, c.decision, c.text)
			if err := factoryd.DecideHoldout(context.Background(), r.pg, id, 1, 1, "okay", "sebastian"); !errors.Is(err, factoryd.ErrAnswered) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestAHoldoutClickWithAnUnknownVerbOrRowIsRefused(t *testing.T) {
	r, id := holdoutRig(t)
	ctx := context.Background()
	if _, err := r.pg.PutPlanProofs(ctx, id, 1, proposed(1)); err != nil {
		t.Fatal(err)
	}
	err := factoryd.DecideHoldout(ctx, r.pg, id, 1, 1, "maybe", "sebastian")
	if !errors.Is(err, factoryd.ErrHoldoutClick) || err.Error() != "the hold-out takes no such click now: maybe" {
		t.Fatalf("verb: %v", err)
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, id, 1, 9, "drop", "sebastian"); !errors.Is(err, factoryd.ErrNoHoldout) {
		t.Fatalf("row: %v", err)
	}
}

func TestOkayKeepsAProposalAndASecondClickIsRefused(t *testing.T) {
	r, id := holdoutRig(t)
	ctx := context.Background()
	if _, err := r.pg.PutPlanProofs(ctx, id, 1, proposed(1)); err != nil {
		t.Fatal(err)
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, id, 1, 1, "okay", "sebastian"); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, r, id); got != factoryd.ProofOkayed {
		t.Fatalf("state = %s", got)
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, id, 1, 1, "drop", "sebastian"); !errors.Is(err, factoryd.ErrHoldoutClick) {
		t.Fatalf("second click: %v", err)
	}
}

func TestDropDropsAProposal(t *testing.T) {
	r, id := holdoutRig(t)
	ctx := context.Background()
	if _, err := r.pg.PutPlanProofs(ctx, id, 1, proposed(1)); err != nil {
		t.Fatal(err)
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, id, 1, 1, "drop", "sebastian"); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, r, id); got != factoryd.ProofDropped {
		t.Fatalf("state = %s", got)
	}
}

func TestAConfirmationAskedAgainOpensTheNewestRoundToClicks(t *testing.T) {
	r, id := holdoutRig(t)
	ctx := context.Background()
	for _, sha := range []string{"sha2", "sha3"} {
		if _, err := r.pg.AddPlanRevision(ctx, id, json.RawMessage(`{"summary":"`+sha+`"}`), sha); err != nil {
			t.Fatal(err)
		}
	}
	confirm(t, r, id, 2, factoryd.DecisionConfirm, "")
	if _, err := r.pg.PutPlanProofs(ctx, id, 3, proposed(3)); err != nil {
		t.Fatal(err)
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, id, 3, 1, "okay", "sebastian"); err != nil {
		t.Fatalf("revision 2 confirmed, round 3's hold-out: %v", err)
	}
	if got := stateOf(t, r, id); got != factoryd.ProofOkayed {
		t.Fatalf("state = %s", got)
	}
	confirm(t, r, id, 3, factoryd.DecisionConfirm, "")
	if err := factoryd.DecideHoldout(ctx, r.pg, id, 3, 1, "drop", "sebastian"); !errors.Is(err, factoryd.ErrAnswered) {
		t.Fatalf("revision 3 confirmed: %v", err)
	}
}
