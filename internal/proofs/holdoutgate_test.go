package proofs_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func blindPlanOf(t *testing.T) factoryd.Plan {
	t.Helper()
	return factoryd.Plan{Summary: "s",
		Criteria: []factoryd.PlanCriterion{{ID: "green_login", Kind: factoryd.CriterionTest, Claim: "a login answers 200", Inputs: "POST /login", Expected: "200"}},
		Cards: []factoryd.PlanCard{{Key: "integ", Role: factoryd.RoleIntegration,
			Acceptance: []factoryd.PlanItem{{Criterion: "green_login", Text: "the login answers"}}}}}
}

// blindRig is the integration card of a plan whose criterion green_login and hold-outs 2 to 1+n are stored.
func blindRig(t *testing.T, holdouts ...string) (*rig, string) {
	t.Helper()
	r := planRig(t, blindPlanOf(t))
	ctx := context.Background()
	rows := []factoryd.PlanProof{{Idx: 1, Round: 1, ID: "green_login", Origin: factoryd.ProofOriginCriterion, Criterion: "green_login", State: factoryd.ProofStored,
		Suite: "proofs/green_login", Name: "TestLogin", Path: "proofs/green_login/green_login_test.go", Code: "package green_login"}}
	for i, id := range holdouts {
		rows = append(rows, factoryd.PlanProof{Idx: 2 + i, Round: 1, ID: id, Origin: factoryd.ProofOriginHoldout, State: factoryd.ProofStored,
			Suite: "proofs/" + id, Name: "Test" + id, Path: "proofs/" + id + "/" + id + "_test.go", Code: "package " + id})
	}
	if _, err := r.pg.PutPlanProofs(ctx, r.holdoutPlan(), 1, rows); err != nil {
		t.Fatal(err)
	}
	card := "c-" + r.holdoutPlan()
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: card, Kind: "agent", Track: "direct", Status: "running", Repository: r.repo, Source: factoryd.SourcePlan,
		Parent: r.holdoutPlan(), PlanKey: "integ", Objective: "card", BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	return r, card
}

// gateCriteria runs the criteria gate on pull request pr of the card at the rig's head.
// pull opens the rig's pull request from the card branch and returns its number.
func (r *rig) pull() int64 {
	r.t.Helper()
	return r.fj.AddPull(r.repo, r.repo, "card", "main", r.fj.BotUser, "the card").Number
}

func (r *rig) gateCriteria(card string, pr int64) (factoryd.CriteriaResult, error) {
	r.t.Helper()
	val, err := r.activity(context.Background(), factoryd.ActivityGateCriteria, card, pr, r.head, "")
	var res factoryd.CriteriaResult
	if err == nil {
		err = val.Get(&res)
	}
	return res, err
}

// A hold-out the gate does not open stays stored, and the timeline line of the gate names its dry verdict by
// entry id: green for one that passes, red for one that fails and unrunnable for one the pod never started.
func TestTheGateNamesTheDryVerdictOfEachHoldoutThatStaysStored(t *testing.T) {
	r, card := blindRig(t, "door_state", "lock_log", "key_log")
	r.cluster.script(runs(proofLines(
		passedRun(t, "green_login", "TestLogin"),
		passedRun(t, "holdout-2", "Testdoor_state"),
		harness.ProofRun{ID: "holdout-3", Exit: -1, Output: "proofs mode: write proofs/lock_log/lock_log_test.go: no room"},
		harness.ProofRun{ID: "holdout-4", Exit: 1, Report: gz(t, junit(`<testcase name="Testkey_log"><failure message="Failed">--- FAIL: Testkey_log (0.00s)</failure></testcase>`))},
	)))
	res, err := r.gateCriteria(card, r.pull())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 0 || res.Escalate != "" {
		t.Fatalf("result = %+v, want no finding", res)
	}
	got := r.timelineLine(card, "gate_criteria")["holdouts"]
	b, _ := json.Marshal(got)
	if want := `[{"id":"holdout-2","verdict":"green"},{"id":"holdout-3","verdict":"unrunnable"},{"id":"holdout-4","verdict":"red"}]`; string(b) != want {
		t.Fatalf("timeline holdouts = %s, want %s", b, want)
	}
}

// A pod that ends before it reaches the hold-outs fails the gate, so the activity runs again. An unreached
// hold-out has no verdict, and nothing lands: no row and no line.
func TestTheGateFailsWhenThePodEndsBeforeTheHoldouts(t *testing.T) {
	r, card := blindRig(t, "door_state")
	body := proofLines(passedRun(t, "green_login", "TestLogin"))
	r.cluster.script(runs(body[:strings.LastIndex(strings.TrimSuffix(body, "\n"), "\n")+1]))
	// the pod exits once it has been handed its list, short of the closing line
	go func() {
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			r.worker.mu.Lock()
			handed := len(r.worker.lists) > 0
			r.worker.mu.Unlock()
			if pods := r.cluster.created(); handed && len(pods) > 0 {
				r.cluster.api.Put("/api/v1/namespaces/factory-agents-"+card+"/pods/"+pods[0], `{"metadata":{"name":"`+pods[0]+`"},"status":{"phase":"Failed","podIP":"127.0.0.1"}}`)
				return
			}
		}
	}()
	_, err := r.gateCriteria(card, r.pull())
	if err == nil || !strings.Contains(err.Error(), "the proofs pod ended early: 1 of 2 entries unreported") {
		t.Fatalf("err = %v, want the early end", err)
	}
	if rows, _ := r.pg.CriteriaVerdicts(context.Background(), card); len(rows) != 0 {
		t.Fatalf("rows %+v, want nothing landed", rows)
	}
}

// The settlement settles at once: no audit runs, so a history that recorded a red hold-out ends its criteria
// loop. No pod, no model call, the row as it was and nothing in the ledger.
func TestTheSettlementSettlesAtOnce(t *testing.T) {
	r, card := blindRig(t, "door_state")
	ctx := context.Background()
	before := r.proofRows()
	val, err := r.activity(ctx, factoryd.ActivityHoldoutSettlement, card, int64(0), int64(9), "c1",
		[]factoryd.HoldoutGateResult{{Idx: 2, ID: "door_state", Verdict: "red", Evidence: "Failed --- FAIL: TestDoorState (0.01s)"}})
	if err != nil {
		t.Fatal(err)
	}
	var res factoryd.HoldoutSettlement
	if err := val.Get(&res); err != nil || !reflect.DeepEqual(res, factoryd.HoldoutSettlement{Settled: true}) {
		t.Fatalf("settlement = %+v, %v; want settled alone", res, err)
	}
	if pods, asked := r.cluster.created(), r.gateway.asked(); len(pods) != 0 || len(asked) != 0 {
		t.Fatalf("pods %q, model calls %d; want none", pods, len(asked))
	}
	if after := r.proofRows(); !reflect.DeepEqual(after, before) {
		t.Fatalf("rows = %+v, want %+v", after, before)
	}
	if catches, err := r.pg.PlanCatches(ctx, r.holdoutPlan()); err != nil || len(catches) != 0 {
		t.Fatalf("catches = %+v, %v; want none", catches, err)
	}
}
