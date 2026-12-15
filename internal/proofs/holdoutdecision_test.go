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
