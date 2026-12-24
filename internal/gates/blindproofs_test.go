package gates_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The criteria gate runs a criterion by its stored or opened proof alone: a
// criterion whose row is in another state is held, a hold-out that is not
// stored runs no test, each is a line for the human, and a held criterion
// leaves the builder no finding. With no prover class in the policy no
// prover will store them, and each line says so.
func TestTheGateHoldsACriterionWhoseProofIsNotStoredAndRunsNoTestOfAnotherState(t *testing.T) {
	filed := storedCriterion(2, "group_open")
	filed.State = gateresults.ProofFiled
	okayed := gateresults.PlanProof{Idx: 3, Round: 1, Origin: gateresults.ProofOriginHoldout, ID: "key_log", Claim: "c", Inputs: "i", Expected: "e",
		State: gateresults.ProofOkayed, Suite: "proofs/key_log", Name: "TestKeyLog", Path: "proofs/key_log/key_log_test.go", Code: "package key_log"}
	r := newGateRig(t, gateRigCriteria(testCriterion("size_bound"), testCriterion("group_open"), testCriterion("no_proof")),
		storedCriterion(1, "size_bound"), filed, okayed)
	r.cluster.script(podRuns(proofLog(passCriterion(t, "size_bound", "Testsize_bound"))))
	res, err := r.gate()
	if err != nil || len(res.Findings) != 0 {
		t.Fatalf("result = %+v, %v; want no finding", res, err)
	}
	const none = "the policy has no prover class of session report, so no prover runs."
	late := func(id string) string { return "Criterion " + id + " has no stored proof: " + none }
	if want := []string{late("group_open"), late("no_proof"), "Extra promise holdout-3 has no stored test: " + none}; !slices.Equal(res.Card, want) {
		t.Errorf("card lines = %q, want %q", res.Card, want)
	}
	row := func(id, verdict, evidence string) gateresults.CriterionVerdict {
		return gateresults.CriterionVerdict{Criterion: id, Verdict: verdict, Evidence: evidence, Kind: plans.CriterionTest,
			Source: factoryd.CriteriaSourceGate, DecidedBy: kernel.FactoryDecider}
	}
	wantRows := []gateresults.CriterionVerdict{
		row("group_open", "unmet", late("group_open")),
		row("no_proof", "unmet", late("no_proof")),
		row("size_bound", "met", "blind: criterion size_bound: Testsize_bound in ./proofs/size_bound passed"),
	}
	if got := r.verdicts("t1"); !slices.Equal(got, wantRows) {
		t.Errorf("verdict rows = %+v, want %+v", got, wantRows)
	}
	var list []harness.Proof
	if len(r.worker.lists) != 1 || json.Unmarshal([]byte(r.worker.lists[0]), &list) != nil || len(list) != 1 || list[0].ID != "size_bound" {
		t.Errorf("posted lists = %q, want size_bound alone", r.worker.lists)
	}
	if c := r.comments(); len(c) != 1 || !strings.Contains(c[0], "1 of 3 criteria met") {
		t.Errorf("comments = %q, want one that names 1 of 3 criteria met", c)
	}
}

// A blind proof opens to the builder when its run ran and did not pass; a
// run the pod never started leaves it stored, its code unread.
func TestABlindProofOpensOnlyWhenItsRunRanAndDidNotPass(t *testing.T) {
	r := newGateRig(t, gateRigCriteria(testCriterion("size_bound"), testCriterion("door")), storedCriterion(1, "size_bound"), storedCriterion(2, "door"))
	r.cluster.script(podRuns(proofLog(
		harness.ProofRun{ID: "size_bound", Started: true, Exit: 1, Report: proofGzip(t, proofJunit(`<testcase name="Testsize_bound"><failure message="Failed">want 400, got 404</failure></testcase>`))},
		harness.ProofRun{ID: "door", Exit: -1, Output: "proofs mode: the run's 35m0s ran out before this entry"})))
	res, err := r.gate()
	if err != nil || len(res.Findings) != 2 {
		t.Fatalf("result = %+v, %v; want two findings", res, err)
	}
	if want := "criterion size_bound: its blind proof ran red at " + r.head[:7] + ". It is open now."; !strings.HasPrefix(res.Findings[0], want) ||
		!strings.Contains(res.Findings[0], "package size_bound") {
		t.Errorf("finding 0 = %q, want it to open size_bound with its code", res.Findings[0])
	}
	if want := "criterion door: Testdoor in ./proofs/door: check test wrote no report (exit -1): proofs mode: the run's 35m0s ran out before this entry"; res.Findings[1] != want {
		t.Errorf("finding 1 = %q, want %q", res.Findings[1], want)
	}
	for _, task := range []string{"t1", gateRigPlan} {
		if ev := r.g5ProofOpened(task); len(ev) != 1 || ev[0]["criterion"] != "size_bound" {
			t.Errorf("proof_opened on %s = %v, want size_bound alone", task, ev)
		}
	}
	rows, err := r.pg.PlanProofs(t.Context(), gateRigPlan)
	if err != nil || len(rows) != 2 || rows[0].State != gateresults.ProofOpened || rows[1].State != gateresults.ProofStored {
		t.Errorf("proof rows = %+v, %v; want size_bound opened and door stored", rows, err)
	}
}

// An opened hold-out is read like an opened criterion: its pass is met on
// the line, never counted among the criteria, never a dry verdict.
func TestAnOpenedHoldoutThatPassesIsMetOnTheLineAndNotCounted(t *testing.T) {
	holdout := gateresults.PlanProof{Idx: 2, Round: 1, Origin: gateresults.ProofOriginHoldout, ID: "key_log", Claim: "c", Inputs: "i", Expected: "e",
		State: gateresults.ProofOpened, Suite: "proofs/key_log", Name: "TestKeyLog", Path: "proofs/key_log/key_log_test.go", Code: "package key_log"}
	r := newGateRig(t, gateRigCriteria(testCriterion("size_bound")), storedCriterion(1, "size_bound"), holdout)
	r.g5commit(map[string]string{holdout.Path: holdout.Code})
	r.cluster.script(podRuns(proofLog(passCriterion(t, "size_bound", "Testsize_bound"), passCriterion(t, "holdout-2", "TestKeyLog"))))
	res, err := r.gate()
	if err != nil || len(res.Findings) != 0 {
		t.Fatalf("result = %+v, %v; want no finding", res, err)
	}
	if c := r.comments(); len(c) != 1 || !strings.Contains(c[0], "1 of 1 criteria met") {
		t.Errorf("comments = %q, want one that names 1 of 1 criteria met", c)
	}
	var ids []string
	var met []any
	for _, p := range r.g5proofsOf() {
		ids, met = append(ids, p["id"].(string)), append(met, p["met"])
	}
	if !slices.Equal(ids, []string{"size_bound", "key_log"}) || !slices.Equal(met, []any{true, true}) {
		t.Errorf("the line's proofs = %v met %v, want size_bound and key_log, both met", ids, met)
	}
	if h := r.timelineStep("gate_criteria")["holdouts"]; len(h.([]any)) != 0 {
		t.Errorf("dry verdicts = %v, want none for an opened hold-out", h)
	}
	if rows := r.verdicts("t1"); len(rows) != 1 || rows[0].Criterion != "size_bound" {
		t.Errorf("verdict rows = %+v, want size_bound alone", rows)
	}
}

// While the plan's prover may still store its proofs, the gate runs no
// test, holds each criterion on its missing proof and asks: before the
// prover opens, that it starts after the foundation card; once it is
// open, which prover it waits on.
func TestTheGateWaitsOnAProverThatMayStillStoreItsProofs(t *testing.T) {
	r := newGateRigIn(t, true, gateRigCriteria(testCriterion("size_bound")))
	const again = " Answer once it has stored them or ended."
	res, err := r.gate()
	if want := "The plan's prover has not started, and the plan owes 1 of the plan's 1 proof.\nIt starts once the plan's foundation card, if the plan names one, is done." + again; err != nil || res.Escalate != want {
		t.Fatalf("ask = %q, %v; want %q", res.Escalate, err, want)
	}
	if err := r.pg.CreateTask(context.Background(), kernel.Task{ID: "t-prover", Kind: "agent", Track: policy.TrackDirect, Status: "queued", Repository: repoFull,
		Process: "maintenance", Parent: gateRigPlan, Source: kernel.SourceProver, RequiredCapabilities: []string{policy.ClassProver}, BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	res, err = r.gate()
	if want := "The plan's prover t-prover owes 1 of the plan's 1 proof.\nIt is queued, running or waiting for an answer on its own card." + again; err != nil || res.Escalate != want {
		t.Fatalf("ask = %q, %v; want %q", res.Escalate, err, want)
	}
	want := []gateresults.CriterionVerdict{{Criterion: "size_bound", Verdict: "unmet", Evidence: "criterion size_bound: no stored proof", Kind: plans.CriterionTest,
		Source: factoryd.CriteriaSourceGate, DecidedBy: kernel.FactoryDecider}}
	if got := r.verdicts("t1"); !slices.Equal(got, want) {
		t.Errorf("verdict rows = %+v, want %+v", got, want)
	}
	if len(r.worker.lists) != 0 {
		t.Errorf("posted lists = %q, want none", r.worker.lists)
	}
}

// A stored proof whose package does not build at the gate's head, as one
// whose code the stage's cards never added, opens to the builder as a red
// one does: the gate ends, its row is unmet, and a hold-out's opens too.
func TestABlindProofThatDoesNotBuildAtTheGatesHeadOpens(t *testing.T) {
	holdout := gateresults.PlanProof{Idx: 2, Round: 1, Origin: gateresults.ProofOriginHoldout, ID: "key_log", Claim: "c", Inputs: "i", Expected: "e",
		State: gateresults.ProofStored, Result: gateresults.ProofMissing, Suite: "proofs/key_log", Name: "TestKeyLog", Path: "proofs/key_log/key_log_test.go", Code: "package key_log"}
	size := storedCriterion(1, "size_bound")
	size.Result = gateresults.ProofMissing
	r := newGateRig(t, gateRigCriteria(testCriterion("size_bound")), size, holdout)
	broken := func(id, pkg string) harness.ProofRun {
		return harness.ProofRun{ID: id, Started: true, Exit: 1, Output: "# x/" + pkg + "\n" + pkg + "_test.go:9:2: undefined: board.Serialise\nFAIL\tx/" + pkg + " [build failed]\n",
			Report: proofGzip(t, proofJunit(`<testcase classname="" name="TestMain"><failure message="Failed">FAIL&#x9;x/`+pkg+` [build failed]&#xA;</failure></testcase>`))}
	}
	r.cluster.script(podRuns(proofLog(broken("size_bound", "size_bound"), broken("holdout-2", "key_log"))))
	res, err := r.gate()
	if err != nil || len(res.Findings) != 2 {
		t.Fatalf("result = %+v, %v; want two findings", res, err)
	}
	at := r.head[:7]
	for i, want := range []string{"criterion size_bound: its blind proof ran no test of its name at " + at + ". It is open now.",
		"extra promise key_log: its blind proof ran no test of its name at " + at + ". It is open now."} {
		if !strings.HasPrefix(res.Findings[i], want) {
			t.Errorf("finding %d = %q, want it to open with %q", i, res.Findings[i], want)
		}
	}
	if rows := r.verdicts("t1"); len(rows) != 1 || rows[0].Criterion != "size_bound" || rows[0].Verdict != "unmet" {
		t.Errorf("verdict rows = %+v, want size_bound unmet", rows)
	}
	rows, err := r.pg.PlanProofs(t.Context(), gateRigPlan)
	if err != nil || len(rows) != 2 || rows[0].State != gateresults.ProofOpened || rows[1].State != gateresults.ProofOpened {
		t.Errorf("proof rows = %+v, %v; want both opened", rows, err)
	}
}

// A row the run at main flagged before its result became a fact reads by
// its judgment alone: flagged and judged can make it pass, or not judged,
// it runs blind; judged a broken test, it opens with no try.
func TestARowFlaggedBeforeReadsByItsJudgment(t *testing.T) {
	r := newGateRig(t, gateRigCriteria(testCriterion("size_bound"), testCriterion("door")), storedCriterion(1, "size_bound"), storedCriterion(2, "door"))
	if _, err := r.pg.DB().Exec(`UPDATE plan_proofs SET flag = 'unrunnable', result = 'missing' WHERE task_id = $1`, gateRigPlan); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.JudgePlanProofs(t.Context(), gateRigPlan, []gateresults.PlanProof{{Idx: 2, Judgment: gateresults.JudgmentCannotPass, Blocker: gateresults.BlockerBrokenTest,
		JudgmentReason: "It asserts nothing.", Recommendation: "Assert the 200."}}); err != nil {
		t.Fatal(err)
	}
	r.cluster.script(podRuns(proofLog(passCriterion(t, "size_bound", "Testsize_bound"))))
	res, err := r.gate()
	if err != nil || len(res.Findings) != 1 {
		t.Fatalf("result = %+v, %v; want one finding", res, err)
	}
	if want := "criterion door: the review model judged its test broken, so it had no blind try. It is open now."; !strings.HasPrefix(res.Findings[0], want) ||
		!strings.Contains(res.Findings[0], ". The test is what to fix first: make it fail on code that breaks its claim") || strings.Contains(res.Findings[0], "and make it pass:") ||
		!strings.Contains(res.Findings[0], "\nThe review model found: It asserts nothing.\nIt recommends: Assert the 200.\n") {
		t.Errorf("finding = %q, want it to open with %q, the test to fix with one order, and the judgment's reason and recommendation", res.Findings[0], want)
	}
	var list []harness.Proof
	if len(r.worker.lists) != 1 || json.Unmarshal([]byte(r.worker.lists[0]), &list) != nil || len(list) != 1 || list[0].ID != "size_bound" {
		t.Errorf("posted lists = %q, want size_bound alone", r.worker.lists)
	}
	if rows := r.verdicts("t1"); len(rows) != 2 || rows[1].Criterion != "size_bound" || rows[1].Verdict != "met" || rows[0].Verdict != "unmet" {
		t.Errorf("verdict rows = %+v, want door unmet and size_bound met", rows)
	}
	if ev := r.g5ProofOpened("t1"); len(ev) != 1 || ev[0]["criterion"] != "door" || ev[0]["outcome"] != "broken" || ev[0]["message"] != "It asserts nothing." {
		t.Errorf("proof_opened = %v, want door, broken, with the judgment's reason", ev)
	}
}

// passedRig is the gate on plan criterion size_bound, whose stored test
// passed at main, its row judged as judged gives, nil for unjudged.
func passedRig(t *testing.T, judged *gateresults.PlanProof) *gateRig {
	r := newGateRig(t, gateRigCriteria(testCriterion("size_bound")), storedCriterion(1, "size_bound"))
	if _, err := r.pg.DB().Exec(`UPDATE plan_proofs SET result = 'passed' WHERE task_id = $1`, gateRigPlan); err != nil {
		t.Fatal(err)
	}
	if judged != nil {
		judged.Idx = 1
		if err := r.pg.JudgePlanProofs(t.Context(), gateRigPlan, []gateresults.PlanProof{*judged}); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// A test that passed at main meets nothing before the judgment says what
// it asserts: unjudged, or judged before that question, the gate runs no
// test and waits, saying what for; once its judgment ended with no answer
// it opens with no blind try; asserting nothing, it opens with the
// judgment's reason; asserting its claim, it runs blind and meets it.
func TestATestThatPassedAtMainWaitsForWhatItAsserts(t *testing.T) {
	const wait = "Tests of the plan that passed at main wait for the review model's judgment of whether each proves its claim: size_bound.\n" +
		"The judgment runs within minutes; once it has ended without an answer, the gate opens each such test without a blind try. Answer once it has judged them."
	for name, judged := range map[string]*gateresults.PlanProof{"unjudged": nil, "judged before": {Judgment: gateresults.JudgmentCanPass, JudgmentReason: "r"}} {
		t.Run(name, func(t *testing.T) {
			r := passedRig(t, judged)
			res, err := r.gate()
			if err != nil || res.Escalate != wait {
				t.Fatalf("result = %+v, %v; want the ask %q", res, err, wait)
			}
			if len(r.worker.lists) != 0 {
				t.Errorf("posted lists = %q, want none", r.worker.lists)
			}
		})
	}
	t.Run("its judgment ended", func(t *testing.T) {
		r := passedRig(t, nil)
		for range 3 {
			if _, err := r.pg.Record(t.Context(), kernel.Event{Repository: repoFull, TaskID: gateRigPlan, Kind: kernel.EventProofsNotJudged, Actor: kernel.FactoryDecider,
				Via: kernel.ViaFactoryd, Detail: map[string]any{"reason": "the provider refused", "revision": 1}}); err != nil {
				t.Fatal(err)
			}
		}
		res, err := r.gate()
		want := "criterion size_bound: its test passed at main, and the review model could not judge whether it proves its claim, so it had no blind try. It is open now."
		if err != nil || len(res.Findings) != 1 || !strings.HasPrefix(res.Findings[0], want) {
			t.Fatalf("result = %+v, %v; want one finding opening with %q", res, err, want)
		}
		if rows := r.verdicts("t1"); len(rows) != 1 || rows[0].Verdict != "unmet" || len(r.worker.lists) != 0 {
			t.Errorf("verdict rows = %+v, lists %q; want size_bound unmet with no run", rows, r.worker.lists)
		}
	})
	t.Run("it asserts nothing", func(t *testing.T) {
		r := passedRig(t, &gateresults.PlanProof{Judgment: gateresults.JudgmentCanPass, JudgmentReason: "The test checks only that New returns.", Asserts: gateresults.AssertsNothing})
		res, err := r.gate()
		want := "criterion size_bound: its test passed at main, and the review model judged that it would pass whatever the code did, so it had no blind try. It is open now."
		if err != nil || len(res.Findings) != 1 || !strings.HasPrefix(res.Findings[0], want) || !strings.Contains(res.Findings[0], "\nThe review model found: The test checks only that New returns.\n") {
			t.Fatalf("result = %+v, %v; want one finding opening with %q and the judgment's reason", res, err, want)
		}
		if rows := r.verdicts("t1"); len(rows) != 1 || rows[0].Verdict != "unmet" || len(r.worker.lists) != 0 {
			t.Errorf("verdict rows = %+v, lists %q; want size_bound unmet with no run", rows, r.worker.lists)
		}
	})
	t.Run("it asserts its claim", func(t *testing.T) {
		r := passedRig(t, &gateresults.PlanProof{Judgment: gateresults.JudgmentCanPass, JudgmentReason: "r", Asserts: gateresults.AssertsClaim})
		r.cluster.script(podRuns(proofLog(passCriterion(t, "size_bound", "Testsize_bound"))))
		res, err := r.gate()
		if err != nil || len(res.Findings) != 0 || res.Escalate != "" {
			t.Fatalf("result = %+v, %v; want no finding", res, err)
		}
		if rows := r.verdicts("t1"); len(rows) != 1 || rows[0].Verdict != "met" || len(r.worker.lists) != 1 {
			t.Errorf("verdict rows = %+v, lists %q; want size_bound met by its blind run", rows, r.worker.lists)
		}
	})
}
