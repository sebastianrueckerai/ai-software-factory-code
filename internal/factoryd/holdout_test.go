package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The dry verdict, hand-derived one outcome at a time: a failure is red,
// a pass green, and anything else (no such test, a build that fails, a
// skip, no report) unrunnable; the evidence is one line, shortened.
func TestHoldoutDryVerdict(t *testing.T) {
	for name, tc := range map[string]struct {
		o       proofOutcome
		wantDry string
		wantEv  string
	}{
		"red":           {proofOutcome{proofFailed, "Failed\n--- FAIL: TestX (0.00s)"}, "red", "Failed --- FAIL: TestX (0.00s)"},
		"green":         {proofOutcome{proofPassed, ""}, "green", ""},
		"build failed":  {proofOutcome{proofMissing, "Failed\nFAIL\tsf/repo/.holdout2 [build failed]"}, "unrunnable", "Failed FAIL sf/repo/.holdout2 [build failed]"},
		"skipped":       {proofOutcome{proofSkipped, "no db"}, "unrunnable", "no db"},
		"no report":     {proofOutcome{proofNoReport, "check test wrote no report (exit 1)"}, "unrunnable", "check test wrote no report (exit 1)"},
		"long evidence": {proofOutcome{proofFailed, strings.Repeat("a", 250)}, "red", strings.Repeat("a", 200) + "..."},
	} {
		t.Run(name, func(t *testing.T) {
			dry, ev := holdoutDryVerdict(tc.o)
			if dry != tc.wantDry || ev != tc.wantEv {
				t.Fatalf("dry verdict = (%q, %q), want (%q, %q)", dry, ev, tc.wantDry, tc.wantEv)
			}
		})
	}
}

// A plan task for an askHoldouts round: coder-classed so the review
// model answers, on the repo the reverts read from.
func holdoutPlanTask() Task {
	return Task{ID: "plan1", Kind: "agent", Status: "running", Repository: "sf/repo", SHA: "base",
		Process: "maintenance", RequiredCapabilities: []string{policy.ClassCoder}, BudgetEUR: 2, Track: "direct"}
}

// holdoutCriteriaPlan is the plan a proposal reads: the spec's outcome
// and one criterion.
func holdoutCriteriaPlan() Plan {
	return Plan{Spec: &Spec{Outcome: "The door opens only for a key that fits the lock", Glossary: []string{"the lock"}},
		Criteria: []PlanCriterion{{ID: "green_login", Kind: "test", Claim: "a login answers 200", Inputs: "POST /login", Expected: "200"}}}
}

// askHoldouts runs the whole round in one model call: the review model proposes claims beside the plan's
// criteria and past failures. A compound claim is an ask and is refused. No code is drafted and nothing runs.
func TestAskHoldoutsProposesClaimsWithoutCode(t *testing.T) {
	kube := newFakeKube()
	objects := &fakeObjectStore{}
	r, hub, store := newTestRunner(t, holdoutPlanTask(), kube, objects)
	store.tasks["r1"] = Task{ID: "r1", Repository: "sf/repo", Source: SourceRevert, Objective: "the slug broke on BAD000\nsecond line"}
	door := "{\"id\":\"door_state\",\"claim\":\"The door stays shut until a key that fits turns the lock\",\"inputs\":\"POST /doors/1/open with key 9\",\"expected\":\"403 and the door row still shut\"}"
	ll := &fakeLiteLLM{contents: []string{"{\"holdouts\":[" + door + "," +
		"{\"id\":\"slug_403\",\"claim\":\"The issue names no replacement for the slug. Is the 403 the right answer?\",\"inputs\":\"GET /slugs/gone\",\"expected\":\"403\"}]}",
		"{\"holdouts\":[" + door + "]}"}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	if err := r.askHoldouts(context.Background(), holdoutPlanTask(), 1, holdoutCriteriaPlan()); err != nil {
		t.Fatal(err)
	}
	rows, err := store.PlanProofs(context.Background(), "plan1")
	want := []PlanProof{
		{Idx: 1, Round: 1, ID: "door_state", Origin: ProofOriginHoldout, Claim: "The door stays shut until a key that fits turns the lock",
			Inputs: "POST /doors/1/open with key 9", Expected: "403 and the door row still shut", State: ProofProposed},
	}
	if err != nil || !slices.Equal(rows, want) {
		t.Fatalf("rows = %+v, %v\nwant %+v", rows, err, want)
	}
	if len(kube.podOrder) != 0 || len(hub.minted()) != 0 {
		t.Fatalf("pods %d, mints %v; want none", len(kube.podOrder), hub.minted())
	}
	if len(ll.chats) != 2 || ll.chats[0]["model"] != "big" || ll.chats[1]["model"] != "big" || !slices.Equal(ll.purposes, []string{"review", "review"}) {
		t.Fatalf("chats %v, purposes %v", ll.chats, ll.purposes)
	}
	in := userMessage(ll.chats[0])
	for _, want := range []string{"green_login", "the slug broke on BAD000", "The door opens only for a key that fits the lock"} {
		if !strings.Contains(in, want) {
			t.Fatalf("the proposal call lacks %q: %s", want, in)
		}
	}
	tl := string(objGet(objects, "sessions/plan1/timeline.jsonl"))
	for _, want := range []string{`"step":"holdouts_proposed"`, `"round":1`, `"holdouts":["holdout-1"]`} {
		if !strings.Contains(tl, want) {
			t.Fatalf("timeline lacks %s: %s", want, tl)
		}
	}
	if strings.Contains(tl, "door_state") || strings.Contains(tl, "slug_403") {
		t.Fatalf("the timeline names a hold-out by the model's id: %s", tl)
	}
}

// The door refuses an id off the charset, a claim with a question mark, an ask, and an id a plan
// criterion holds, each by its line. A claim of 220 runes passes, and a cited past failure decodes.
func TestProposeHoldoutsRefusesWhatTheBoundsDoNotAdmit(t *testing.T) {
	r, _, _, _ := soloRig(t, holdoutPlanTask())
	door := map[string]string{"id": "door_state", "claim": "The door stays shut", "inputs": "key 9", "expected": "403", "from": "the slug broke on BAD000"}
	long := map[string]string{"id": "long_claim", "claim": strings.Repeat("é", 220), "inputs": "i", "expected": "e"}
	first, _ := json.Marshal(map[string]any{"holdouts": []map[string]string{door,
		{"id": "Bad Id", "claim": "c", "inputs": "i", "expected": "e"},
		long,
		{"id": "slug_403", "claim": "The issue names no replacement for the slug. Is the 403 the right answer?", "inputs": "GET /slugs/gone", "expected": "403"},
		{"id": "green_login", "claim": strings.Repeat("é", 200), "inputs": "i", "expected": "e"},
	}})
	second, _ := json.Marshal(map[string]any{"holdouts": []map[string]string{door, long}})
	ll := &fakeLiteLLM{contents: []string{string(first), string(second)}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	task := holdoutPlanTask()
	rows, err := r.proposeHoldouts(context.Background(), task, 1, holdoutCriteriaPlan(), r.callModel(task, policy.PurposeReview), nil)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, h := range rows {
		ids = append(ids, h.ID)
	}
	if !slices.Equal(ids, []string{"door_state", "long_claim"}) || len(ll.chats) != 2 {
		t.Fatalf("ids = %v after %d calls, want door_state and long_claim from rung 1", ids, len(ll.chats))
	}
	want := "\nholdouts[1].id: Bad Id is not 2 to 32 lowercase letters, digits and underscores, a letter first" +
		"\nholdouts[3].claim: one statement, no question and no second sentence" +
		"\nholdouts[4].id: green_login is taken: name it apart"
	if !strings.HasSuffix(refusal(ll, 1), want) {
		t.Fatalf("rung 1's refusal = %q, want it to end in %q", refusal(ll, 1), want)
	}
}

// A claim of two sentences is a background or a compound, not one claim
// to judge: rung 1 of the answer ladder refuses it, and a second proposal
// of an id taken already in the same answer.
func TestHoldoutClaimOfTwoSentencesIsRefused(t *testing.T) {
	r, _, _, _ := soloRig(t, holdoutPlanTask())
	one := map[string]string{"id": "one_sentence", "claim": "It lists rows sorted by name.", "inputs": "GET /rows", "expected": "200"}
	first, _ := json.Marshal(map[string]any{"holdouts": []map[string]string{
		{"id": "two_sentences", "claim": "It lists rows. It sorts them.", "inputs": "GET /rows", "expected": "200"}, one, one}})
	second, _ := json.Marshal(map[string]any{"holdouts": []map[string]string{one}})
	ll := &fakeLiteLLM{contents: []string{string(first), string(second)}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	task := holdoutPlanTask()
	rows, err := r.proposeHoldouts(context.Background(), task, 1, holdoutCriteriaPlan(), r.callModel(task, policy.PurposeReview), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "one_sentence" {
		t.Fatalf("rows %+v, want only one_sentence", rows)
	}
	if want := "\nholdouts[0].claim: one statement, no question and no second sentence\nholdouts[2].id: one_sentence is taken: name it apart"; !strings.HasSuffix(refusal(ll, 1), want) {
		t.Fatalf("rung 1's refusal = %q, want it to end in %q", refusal(ll, 1), want)
	}
}

// A refusal leaves the round empty and the timeline names why: the
// confirmation question stands on its own, nothing waits on the model.
func TestAskHoldoutsRecordsARefusalAndLeavesTheRoundEmpty(t *testing.T) {
	kube := newFakeKube()
	objects := &fakeObjectStore{}
	r, _, store := newTestRunner(t, holdoutPlanTask(), kube, objects)
	ll := &fakeLiteLLM{contents: []string{"the model wrote prose"}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	if err := r.askHoldouts(context.Background(), holdoutPlanTask(), 1, Plan{}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := store.PlanProofs(context.Background(), "plan1"); len(rows) != 0 {
		t.Fatalf("rows = %+v, want none", rows)
	}
	if len(kube.podOrder) != 0 || len(ll.chats) != 3 {
		t.Fatalf("pods %d, chats %d; want the ladder's big, big and premium", len(kube.podOrder), len(ll.chats))
	}
	if reason, _ := timelineStep(t, objects, "plan1", "holdouts_not_drafted")["reason"].(string); reason !=
		"step holdout-proposer on card plan1: no answer of its shape after 3 calls, the last on premium: answered in text, not through the answer tool" {
		t.Fatalf("reason = %q", reason)
	}
}

// A round asks once: rows of the round mean an activity retry, no
// second model call.
func TestAskHoldoutsAsksOnceARound(t *testing.T) {
	r, kube, _, store := soloRig(t, holdoutPlanTask())
	seeded := []PlanProof{{Idx: 1, Round: 1, ID: "door_state", Origin: ProofOriginHoldout, Claim: "c", Inputs: "i", Expected: "e", State: ProofProposed}}
	if _, err := store.PutPlanProofs(context.Background(), "plan1", 1, seeded); err != nil {
		t.Fatal(err)
	}
	ll := &fakeLiteLLM{contents: []string{`{"holdouts":[]}`}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	if err := r.askHoldouts(context.Background(), holdoutPlanTask(), 1, Plan{}); err != nil {
		t.Fatal(err)
	}
	rows, _ := store.PlanProofs(context.Background(), "plan1")
	if len(rows) != 1 || rows[0] != seeded[0] {
		t.Fatalf("rows = %+v, want the round's own untouched", rows)
	}
	if len(ll.chats) != 0 || len(kube.podOrder) != 0 {
		t.Fatalf("chats %d, pods %d; want none", len(ll.chats), len(kube.podOrder))
	}
}

// A criterion's proof the prover filed at a round is no hold-out of it:
// the round's hold-outs are asked still, numbered after the row.
func TestAskHoldoutsAsksARoundThatHoldsOnlyACriterionsProof(t *testing.T) {
	r, _, _, store := soloRig(t, holdoutPlanTask())
	filed := PlanProof{Idx: 1, Round: 1, ID: "green_login", Origin: ProofOriginCriterion, Criterion: "green_login", State: ProofFiled,
		Path: "proofs/green_login/green_login_test.go", Suite: "./proofs/green_login", Name: "TestGreenLogin", Code: "package green_login"}
	store.proofs = map[string][]PlanProof{"plan1": {filed}}
	ll := &fakeLiteLLM{contents: []string{`{"holdouts":[{"id":"key_log","claim":"Every key turn lands in the log","inputs":"three turns of key 7","expected":"three log rows"}]}`}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	if err := r.askHoldouts(context.Background(), holdoutPlanTask(), 1, holdoutCriteriaPlan()); err != nil {
		t.Fatal(err)
	}
	rows, _ := store.PlanProofs(context.Background(), "plan1")
	want := []PlanProof{filed, {Idx: 2, Round: 1, ID: "key_log", Origin: ProofOriginHoldout, Claim: "Every key turn lands in the log",
		Inputs: "three turns of key 7", Expected: "three log rows", State: ProofProposed}}
	if len(ll.chats) != 1 || !slices.Equal(rows, want) {
		t.Fatalf("chats %d, rows %+v; want one call and %+v", len(ll.chats), rows, want)
	}
}

// A new round sweeps the previous round's undecided proposals before it
// asks; the model may then propose none.
func TestAskHoldoutsSweepsThePreviousRoundsProposals(t *testing.T) {
	r, kube, _, store := soloRig(t, holdoutPlanTask())
	if _, err := store.PutPlanProofs(context.Background(), "plan1", 0,
		[]PlanProof{{Idx: 1, Round: 0, ID: "old_gap", Origin: ProofOriginHoldout, State: ProofProposed}}); err != nil {
		t.Fatal(err)
	}
	ll := &fakeLiteLLM{contents: []string{`{"holdouts":[]}`}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	if err := r.askHoldouts(context.Background(), holdoutPlanTask(), 1, Plan{}); err != nil {
		t.Fatal(err)
	}
	rows, _ := store.PlanProofs(context.Background(), "plan1")
	if len(rows) != 1 || rows[0].State != ProofDropped || rows[0].ID != "old_gap" {
		t.Fatalf("rows = %+v, want the round 0 proposal dropped", rows)
	}
	if len(ll.chats) != 1 || len(kube.podOrder) != 0 {
		t.Fatalf("chats %d, pods %d", len(ll.chats), len(kube.podOrder))
	}
}

// DecideHoldout takes the console's okay or drop: only the newest round
// while its confirmation stands unanswered, only on a proposal, and each
// click lands once.
func TestDecideHoldout(t *testing.T) {
	ctx := context.Background()
	newStore := func(t *testing.T) *fakeStore {
		store := newFakeStore()
		store.tasks["t-plan"] = Task{ID: "t-plan", Kind: "agent", Status: "waiting-human", Repository: "sf/repo"}
		if _, err := store.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary":"s"}`), "sha1"); err != nil {
			t.Fatal(err)
		}
		store.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalPlan, TaskID: "t-plan"})
		return store
	}
	proposed := func() []PlanProof {
		return []PlanProof{{Idx: 1, Round: 1, ID: "door_state", Origin: ProofOriginHoldout, State: ProofProposed}}
	}
	t.Run("no plan waiting", func(t *testing.T) {
		store := newFakeStore()
		store.tasks["t-plan"] = Task{ID: "t-plan"}
		if err := DecideHoldout(ctx, store, "t-plan", 1, 1, "okay", "sebastian"); err == nil || err.Error() != "task t-plan has no plan waiting for answers" {
			t.Fatalf("no approval: %v", err)
		}
	})
	t.Run("stale round", func(t *testing.T) {
		store := newStore(t)
		err := DecideHoldout(ctx, store, "t-plan", 2, 1, "okay", "sebastian")
		var stale ErrStalePlan
		if !errors.As(err, &stale) || stale.Newest != 1 || err.Error() != "the plan changed to revision 1; reload" {
			t.Fatalf("stale round: %v", err)
		}
	})
	t.Run("the confirmation answered", func(t *testing.T) {
		store := newStore(t)
		if _, _, err := store.PutPlanConfirmation(ctx, "t-plan", 1, PlanQuestion{Text: "Confirm the plan?"}); err != nil {
			t.Fatal(err)
		}
		if err := store.AnswerPlanQuestion(ctx, "t-plan", 1, 1, DecisionConfirm, "", "sebastian"); err != nil {
			t.Fatal(err)
		}
		if err := DecideHoldout(ctx, store, "t-plan", 1, 1, "okay", "sebastian"); !errors.Is(err, ErrAnswered) {
			t.Fatalf("after the confirmation: %v", err)
		}
	})
	t.Run("the confirmation revised", func(t *testing.T) {
		store := newStore(t)
		if _, _, err := store.PutPlanConfirmation(ctx, "t-plan", 1, PlanQuestion{Text: "Confirm the plan?"}); err != nil {
			t.Fatal(err)
		}
		if err := store.AnswerPlanQuestion(ctx, "t-plan", 1, 1, DecisionRevise, "keep the slate clean", "sebastian"); err != nil {
			t.Fatal(err)
		}
		if err := DecideHoldout(ctx, store, "t-plan", 1, 1, "okay", "sebastian"); !errors.Is(err, ErrAnswered) {
			t.Fatalf("after the revise: %v", err)
		}
	})
	t.Run("no such verb", func(t *testing.T) {
		store := newStore(t)
		if _, err := store.PutPlanProofs(ctx, "t-plan", 1, proposed()); err != nil {
			t.Fatal(err)
		}
		err := DecideHoldout(ctx, store, "t-plan", 1, 1, "maybe", "sebastian")
		if !errors.Is(err, ErrHoldoutClick) || err.Error() != "the hold-out takes no such click now: maybe" {
			t.Fatalf("verb: %v", err)
		}
	})
	t.Run("no such hold-out", func(t *testing.T) {
		store := newStore(t)
		if err := DecideHoldout(ctx, store, "t-plan", 1, 9, "drop", "sebastian"); !errors.Is(err, ErrNoHoldout) {
			t.Fatalf("missing row: %v", err)
		}
	})
	t.Run("okay keeps a proposal", func(t *testing.T) {
		store := newStore(t)
		if _, err := store.PutPlanProofs(ctx, "t-plan", 1, proposed()); err != nil {
			t.Fatal(err)
		}
		if err := DecideHoldout(ctx, store, "t-plan", 1, 1, "okay", "sebastian"); err != nil {
			t.Fatal(err)
		}
		rows, _ := store.PlanProofs(ctx, "t-plan")
		if rows[0].State != ProofOkayed {
			t.Fatalf("row = %+v", rows[0])
		}
		if err := DecideHoldout(ctx, store, "t-plan", 1, 1, "drop", "sebastian"); !errors.Is(err, ErrHoldoutClick) {
			t.Fatalf("a second click: %v", err)
		}
	})
	t.Run("drop drops a proposal", func(t *testing.T) {
		store := newStore(t)
		if _, err := store.PutPlanProofs(ctx, "t-plan", 1, proposed()); err != nil {
			t.Fatal(err)
		}
		if err := DecideHoldout(ctx, store, "t-plan", 1, 1, "drop", "sebastian"); err != nil {
			t.Fatal(err)
		}
		if rows, _ := store.PlanProofs(ctx, "t-plan"); rows[0].State != ProofDropped {
			t.Fatalf("row = %+v", rows[0])
		}
	})
	t.Run("a confirmation asked again", func(t *testing.T) {
		store := newStore(t)
		for _, sha := range []string{"sha2", "sha3"} {
			if _, err := store.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary":"`+sha+`"}`), sha); err != nil {
				t.Fatal(err)
			}
		}
		confirm := func(revision int) {
			if _, _, err := store.PutPlanConfirmation(ctx, "t-plan", revision, PlanQuestion{Text: "Confirm the plan?"}); err != nil {
				t.Fatal(err)
			}
			if err := store.AnswerPlanQuestion(ctx, "t-plan", revision, 1, DecisionConfirm, "", "sebastian"); err != nil {
				t.Fatal(err)
			}
		}
		confirm(2)
		third := proposed()
		third[0].Round = 3
		if _, err := store.PutPlanProofs(ctx, "t-plan", 3, third); err != nil {
			t.Fatal(err)
		}
		if err := DecideHoldout(ctx, store, "t-plan", 3, 1, "okay", "sebastian"); err != nil {
			t.Fatalf("revision 2 confirmed, round 3's hold-out: %v", err)
		}
		if rows, _ := store.PlanProofs(ctx, "t-plan"); rows[0].State != ProofOkayed {
			t.Fatalf("row = %+v", rows[0])
		}
		confirm(3)
		if err := DecideHoldout(ctx, store, "t-plan", 3, 1, "drop", "sebastian"); !errors.Is(err, ErrAnswered) {
			t.Fatalf("revision 3 confirmed: %v", err)
		}
	})
}

// The confirming answer waits for the round's hold-out clicks, and a normal question's answer does not.
// Once every proposal is decided the answer lands, sweeps older stragglers and signals the planner.
func TestAnswerPlanWaitsForTheHoldoutDecisions(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	store.tasks["t-plan"] = Task{ID: "t-plan", Kind: "agent", Status: "waiting-human", Track: "plan", IssueNumber: 20, Repository: "linkshort/linkshort"}
	raw, sha, _ := planSHA(questionPlan())
	store.AddPlanRevision(ctx, "t-plan", raw, sha)
	store.PutPlanQuestions(ctx, "t-plan", 1, questionPlan().Questions)
	if _, _, err := store.PutPlanConfirmation(ctx, "t-plan", 1, PlanQuestion{Text: "Does the plan hold against the spec?"}); err != nil {
		t.Fatal(err)
	}
	store.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalPlan, TaskID: "t-plan"})
	if _, err := store.PutPlanProofs(ctx, "t-plan", 1,
		[]PlanProof{{Idx: 1, Round: 1, ID: "door_state", Origin: ProofOriginHoldout, State: ProofProposed}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutPlanProofs(ctx, "t-plan", 0,
		[]PlanProof{{Idx: 2, Round: 0, ID: "old_gap", Origin: ProofOriginHoldout, State: ProofProposed}}); err != nil {
		t.Fatal(err)
	}
	wf := &signalLog{}
	if err := AnswerPlan(ctx, store, wf, "t-plan", 1, 1, "", "60 seconds", "alice"); err != nil {
		t.Fatalf("a normal answer waits on nothing: %v", err)
	}
	if err := AnswerPlan(ctx, store, wf, "t-plan", 1, 3, DecisionConfirm, "", "sebastian"); !errors.Is(err, ErrHoldoutsOpen) {
		t.Fatalf("the confirming answer: %v", err)
	}
	if err := DecideHoldout(ctx, store, "t-plan", 1, 1, "okay", "sebastian"); err != nil {
		t.Fatal(err)
	}
	if err := AnswerPlan(ctx, store, wf, "t-plan", 1, 3, DecisionConfirm, "", "sebastian"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wf.got, []string{"t-plan plan_answered alice revision 1 index 1", "t-plan plan_answered sebastian revision 1 index 3"}) {
		t.Fatalf("signals %q", wf.got)
	}
	rows, _ := store.PlanProofs(ctx, "t-plan")
	if len(rows) != 2 || rows[0].State != ProofOkayed || rows[1].State != ProofDropped {
		t.Fatalf("rows = %+v, want the round's okayed and the old round swept", rows)
	}
	if open, _ := store.UndecidedProofs(ctx, "t-plan", 1); open != 0 {
		t.Fatalf("round 1 holds %d undecided", open)
	}
}

// A pod that ends before it reaches the hold-outs fails the gate, so the activity runs again. An
// unreached hold-out has no verdict, and nothing lands: no row, no comment, no line.
func TestGateCriteriaFailsWhenThePodEndsBeforeTheHoldouts(t *testing.T) {
	kube := newFakeKube()
	objects := &fakeObjectStore{}
	r, hub, store := newTestRunner(t, seedCriteriaPlan(t), kube, objects)
	proofsWorker(t, r)
	plan, rows := openedGuards(hub, "green_login")
	seedBlindPlan(t, store, plan, append(rows, PlanProof{Idx: 2, Round: 1, ID: "door_state", Origin: ProofOriginHoldout, State: ProofStored, Suite: "proofs/door_state", Name: "TestDoorState",
		Path: "proofs/door_state/door_state_test.go", Code: "package door_state"}))
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		_, err = runCriteria(t, r)
	}()
	body := proofLines(harness.ProofRun{ID: "green_login", Report: junitGz(t, wrap(`<testcase name="TestLogin"></testcase>`))})
	scriptReproPods(kube, body[:strings.LastIndex(body, "\n")])
	<-done
	if err == nil || !strings.Contains(err.Error(), "the proofs pod ended early: 1 of 2 entries unreported") {
		t.Fatalf("err = %v, want the early end", err)
	}
	if rows, _ := store.CriteriaVerdicts(context.Background(), "t1"); len(rows) != 0 || len(hub.comments) != 0 ||
		strings.Contains(timeline(t, objects), `"step":"gate_criteria"`) {
		t.Fatalf("rows %+v, comments %q, timeline %s: want nothing landed", rows, hub.comments, timeline(t, objects))
	}
}

// The settlement settles at once: no audit runs, so a history that
// recorded a red hold-out ends its criteria loop. No pod, no token, no
// model call, the row as it was and nothing in the ledger.
func TestSettleHoldoutsSettlesAtOnce(t *testing.T) {
	ctx := context.Background()
	r, kube, hub, store := soloRig(t, seedCriteriaPlan(t))
	seedPlan(t, store, map[string]string{"integ": RoleIntegration},
		`{"id":"a_green","kind":"invariant","suite":"./a"}`)
	if _, err := store.PutPlanProofs(ctx, "plan1", 1, []PlanProof{{Idx: 1, Round: 1, ID: "door_state", Origin: ProofOriginHoldout, State: ProofStored,
		Name: "TestDoorState", Code: "func TestDoorState(t *testing.T) {}"}}); err != nil {
		t.Fatal(err)
	}
	before, _ := store.PlanProofs(ctx, "plan1")
	val, err := execActivity(t, r, ActivityHoldoutSettlement, "t1", int64(0), int64(9), "c1",
		[]HoldoutGateResult{{Idx: 1, ID: "door_state", Verdict: "red", Evidence: "Failed --- FAIL: TestDoorState (0.01s)"}})
	if err != nil {
		t.Fatal(err)
	}
	var res HoldoutSettlement
	if err := val.Get(&res); err != nil || !reflect.DeepEqual(res, HoldoutSettlement{Settled: true}) {
		t.Fatalf("settlement = %+v, %v; want settled alone", res, err)
	}
	if len(kube.podOrder) != 0 || len(hub.minted()) != 0 {
		t.Fatalf("pods %d, mints %v; want none", len(kube.podOrder), hub.minted())
	}
	if after, _ := store.PlanProofs(ctx, "plan1"); !reflect.DeepEqual(after, before) {
		t.Fatalf("rows = %+v, want %+v", after, before)
	}
	if catches, err := store.PlanCatches(ctx, "plan1"); err != nil || len(catches) != 0 {
		t.Fatalf("catches = %+v, %v; want none", catches, err)
	}
}

// The proof is built from a hold-out's inputs and expected, so the proposal takes them at any length,
// and a claim too: the face shortens the claim. A proposal with a claim of 300 runes and inputs and
// expected of 500 each is stored whole on the first call.
func TestProposeHoldoutsTakesLongTextsWhole(t *testing.T) {
	r, _, _, _ := soloRig(t, holdoutPlanTask())
	claim, inputs, expected := strings.Repeat("c", 300), strings.Repeat("i", 500), strings.Repeat("e", 500)
	answer, _ := json.Marshal(map[string]any{"holdouts": []map[string]string{{"id": "long_texts", "claim": claim, "inputs": inputs, "expected": expected}}})
	ll := &fakeLiteLLM{contents: []string{string(answer)}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	task := holdoutPlanTask()
	rows, err := r.proposeHoldouts(context.Background(), task, 1, holdoutCriteriaPlan(), r.callModel(task, policy.PurposeReview), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || len(ll.chats) != 1 || !strings.HasSuffix(rows[0].Claim, claim) || !strings.HasSuffix(rows[0].Inputs, inputs) || !strings.HasSuffix(rows[0].Expected, expected) {
		t.Fatalf("rows %+v after %d calls, want the one hold-out whole after one", rows, len(ll.chats))
	}
}

// The page of an extra promise shows its claim cut at a word to fit the story's line of StoryMax
// (240) runes, marked with "…". A claim of 60 words keeps 44 of them after "The extra promise: ", 238 runes.
func TestHoldoutPageShortensALongClaim(t *testing.T) {
	claim := strings.Repeat("word ", 60)
	page := OnHoldout(Case{Kind: CasePlanConfirmation, TaskID: "t-plan"}, HoldoutFact{Idx: 1, Claim: claim})
	face := FaceOf(page, Facts{CaseFacts: FactsOf(page), Card: Task{ID: "t-plan", Track: policy.TrackPlan}, Case: page})
	if want := "The extra promise: " + strings.Repeat("word ", 43) + "word…"; face.Story.Happened != want {
		t.Errorf("the story says %q, want %q", face.Story.Happened, want)
	}
}
