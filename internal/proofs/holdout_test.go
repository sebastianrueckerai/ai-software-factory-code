package proofs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

func holdoutCriteriaPlan() plans.Plan {
	return plans.Plan{Summary: "s",
		Spec:     &plans.Spec{Outcome: "The door opens only for a key that fits the lock", Glossary: []string{"the lock"}},
		Criteria: []plans.PlanCriterion{{ID: "green_login", Kind: plans.CriterionTest, Claim: "a login answers 200", Inputs: "POST /login", Expected: "200"}}}
}

// requestPlan asks revision 1 of the plan, which proposes the round's hold-outs.
func (r *rig) requestPlan() error {
	r.t.Helper()
	_, err := r.activity(context.Background(), plans.ActivityRequestPlan, r.plan(), 1, int64(0))
	return err
}

func (r *rig) proofRows() []gateresults.PlanProof {
	r.t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), r.plan())
	if err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func holdoutJSON(id, claim, inputs, expected string) string {
	b, _ := json.Marshal(map[string]string{"id": id, "claim": claim, "inputs": inputs, "expected": expected})
	return string(b)
}

func holdouts(items ...string) string { return `{"holdouts":[` + strings.Join(items, ",") + `]}` }

const doorClaim = "The door stays shut until a key that fits turns the lock"

// The confirmation round runs in one model call: the model proposes claims beside the plan's criteria and
// past failures. A compound claim is an ask and is refused. No code is drafted and nothing runs.
func TestARoundProposesClaimsWithoutCode(t *testing.T) {
	r := newRig(t, false)
	r.seedPlan(holdoutCriteriaPlan(), "running")
	ctx := context.Background()
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "r1", Kind: "agent", Track: "direct", Status: "done", Repository: r.repo, Source: kernel.SourceRevert, IssueNumber: 5000 + r.n,
		Objective: "the slug broke on BAD000\nsecond line"}); err != nil {
		t.Fatal(err)
	}
	door := holdoutJSON("door_state", doorClaim, "POST /doors/1/open with key 9", "403 and the door row still shut")
	r.gateway.answer(
		holdouts(door, holdoutJSON("slug_403", "The issue names no replacement for the slug. Is the 403 the right answer?", "GET /slugs/gone", "403")),
		holdouts(door))
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	want := []gateresults.PlanProof{{Idx: 1, Round: 1, ID: "door_state", Origin: gateresults.ProofOriginHoldout, Claim: doorClaim,
		Inputs: "POST /doors/1/open with key 9", Expected: "403 and the door row still shut", State: gateresults.ProofProposed}}
	if rows := r.proofRows(); !slices.Equal(rows, want) {
		t.Fatalf("rows = %+v\nwant %+v", rows, want)
	}
	if pods := r.cluster.created(); len(pods) != 0 {
		t.Fatalf("pods %q, want none", pods)
	}
	asked := r.gateway.asked()
	if len(asked) != 2 {
		t.Fatalf("%d model calls, want the refused claim's repair to make two", len(asked))
	}
	for _, want := range []string{"green_login", "the slug broke on BAD000", "The door opens only for a key that fits the lock"} {
		if !strings.Contains(asked[0], want) {
			t.Fatalf("the proposal call lacks %q: %s", want, asked[0])
		}
	}
	if strings.Contains(asked[0], "second line") {
		t.Fatalf("the proposal call holds more than the past failure's first line: %s", asked[0])
	}
	step := r.step(r.plan(), "holdouts_proposed")
	if step["round"] != float64(1) || !slices.Equal(anySlice(step["holdouts"]), []string{"holdout-1"}) {
		t.Fatalf("holdouts_proposed = %v, want round 1 and holdout-1", step)
	}
}

func anySlice(v any) []string {
	var out []string
	items, _ := v.([]any)
	for _, i := range items {
		out = append(out, i.(string))
	}
	return out
}

// The confirming answer waits for the round's hold-out clicks, and a normal question's answer does not. Once
// every proposal is decided the answer lands, sweeps older stragglers and signals the planner.
func TestTheConfirmingAnswerWaitsForTheHoldoutDecisions(t *testing.T) {
	p := holdoutCriteriaPlan()
	p.Questions = []plans.PlanQuestion{
		{Text: "How often does the checker probe a site?", Choices: []string{"30 seconds", "60 seconds", "5 minutes"}, Recommended: "60 seconds", Grounds: "a minute catches an outage soon enough",
			Changes: []string{"The checker probes twice a minute.", "The checker probes once a minute.", "The checker probes every five minutes."}},
		{Text: "How long are the results kept?", Choices: []string{"7 days", "30 days"}, Recommended: "30 days", Grounds: "a month covers a billing cycle",
			Changes: []string{"The results go after a week.", "The results stay a month."}},
	}
	r := newRig(t, false)
	r.seedPlan(p, "running")
	ctx := context.Background()
	if _, err := r.pg.PutPlanProofs(ctx, r.plan(), 0,
		[]gateresults.PlanProof{{Idx: 1, Round: 0, ID: "old_gap", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofProposed}}); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(holdouts(holdoutJSON("door_state", doorClaim, "i", "e")))
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	wf := &signalLog{}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.plan(), 1, 1, "", "60 seconds", "alice"); err != nil {
		t.Fatalf("a normal answer waits on nothing: %v", err)
	}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.plan(), 1, 3, plans.DecisionConfirm, "", "sebastian"); !errors.Is(err, factoryd.ErrHoldoutsOpen) {
		t.Fatalf("the confirming answer: %v", err)
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, r.plan(), 1, 2, "okay", "", true); err != nil {
		t.Fatal(err)
	}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.plan(), 1, 3, plans.DecisionConfirm, "", "sebastian"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wf.got, []string{r.plan() + " plan_answered alice revision 1 index 1", r.plan() + " plan_answered sebastian revision 1 index 3"}) {
		t.Fatalf("signals %q", wf.got)
	}
	rows := r.proofRows()
	if len(rows) != 2 || rows[0].ID != "old_gap" || rows[0].State != gateresults.ProofDropped || rows[1].ID != "door_state" || rows[1].State != gateresults.ProofOkayed {
		t.Fatalf("rows = %+v, want the round's okayed and the old round swept", rows)
	}
	if open, _ := r.pg.UndecidedProofs(ctx, r.plan(), 1); open != 0 {
		t.Fatalf("round 1 holds %d undecided", open)
	}
}

// signalLog is the workflow client that records the signals a task gets.
type signalLog struct {
	factoryd.Workflows
	got []string
}

func (w *signalLog) Signal(_ context.Context, taskID, name string, sig activityio.TaskSignal) error {
	w.got = append(w.got, fmt.Sprintf("%s %s %s revision %d index %d", taskID, name, sig.Author, sig.Revision, sig.Index))
	return nil
}

// A human drops a kept extra promise, with a reason, at any time before a
// gate judged it met: a kept one, one the prover stored and one the gate
// opened move to dropped with the reason, so the prover owes them no test
// and the gate runs none, and a filing of the prover that comes after
// leaves the drop as it is. One a gate found green stays. An agent may
// not drop a kept one, a human's drop names its reason, and a kept one
// takes no okay.
func TestAHumanDropsAKeptExtraPromiseUntilAGateMetIt(t *testing.T) {
	r := newRig(t, false)
	p := holdoutCriteriaPlan()
	stored := func(idx int, id, state string) gateresults.PlanProof {
		return gateresults.PlanProof{Idx: idx, Round: 1, ID: id, Origin: gateresults.ProofOriginHoldout, State: state, Claim: "c " + id,
			Path: "proofs/" + id + "/" + id + "_test.go", Suite: "./proofs/" + id, Name: "Test" + id, Code: "package " + id}
	}
	r.seedPlan(p, "done",
		gateresults.PlanProof{Idx: 1, Round: 1, ID: "kept", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed, Claim: "c kept"},
		stored(2, "stored", gateresults.ProofStored), stored(3, "opened", gateresults.ProofOpened), stored(4, "met", gateresults.ProofStored))
	r.cardOf("card-int", "integration", "running")
	ctx := context.Background()
	if _, err := r.pg.DB().ExecContext(ctx, `INSERT INTO events (repository, task_id, kind, actor, via, detail)
		VALUES ($1, 'card-int', 'gate_criteria', 'factoryd', 'factoryd', '{"holdouts": [{"id": "holdout-4", "verdict": "green"}]}')`, r.repo); err != nil {
		t.Fatal(err)
	}
	const why = "The merged parser refuses a double quote in a label."
	for _, c := range []struct {
		idx           int
		verb, reason  string
		human         bool
		want          error
		state, stated string
	}{
		{1, "drop", why, false, factoryd.ErrKeptHoldout, gateresults.ProofOkayed, ""},
		{1, "drop", " ", true, factoryd.ErrDropReason, gateresults.ProofOkayed, ""},
		{1, "okay", "", true, factoryd.ErrHoldoutClick, gateresults.ProofOkayed, ""},
		{1, "drop", why, true, nil, gateresults.ProofDropped, why},
		{1, "drop", why, true, factoryd.ErrHoldoutClick, gateresults.ProofDropped, why},
		{2, "drop", "wrong", true, nil, gateresults.ProofDropped, "wrong"},
		{3, "drop", "wrong too", true, nil, gateresults.ProofDropped, "wrong too"},
		{4, "drop", "late", true, factoryd.ErrHoldoutMet, gateresults.ProofStored, ""},
	} {
		err := factoryd.DecideHoldout(ctx, r.pg, r.plan(), 1, c.idx, c.verb, c.reason, c.human)
		if !errors.Is(err, c.want) && (c.want != nil || err != nil) {
			t.Fatalf("%s of %d (human %v): %v, want %v", c.verb, c.idx, c.human, err, c.want)
		}
		row := r.proofRows()[c.idx-1]
		if row.State != c.state || row.DropReason != c.stated {
			t.Fatalf("after %s of %d: %s %q, want %s %q", c.verb, c.idx, row.State, row.DropReason, c.state, c.stated)
		}
	}
	if err := r.pg.FilePlanProofs(ctx, r.plan(), []gateresults.PlanProof{stored(1, "kept", gateresults.ProofFiled)}); err != nil {
		t.Fatalf("the prover's late filing: %v", err)
	}
	if row := r.proofRows()[0]; row.State != gateresults.ProofDropped || row.Code != "" {
		t.Fatalf("after the prover's late filing: %+v, want the drop to stand", row)
	}
}
