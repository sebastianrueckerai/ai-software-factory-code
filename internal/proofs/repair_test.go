package proofs_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// repairPlan owes the prover one test criterion, door, beside its kept
// extra promises.
func repairPlan() plans.Plan {
	return plans.Plan{Summary: "s", Spec: &plans.Spec{Outcome: "A board round-trips byte for byte."},
		Criteria: []plans.PlanCriterion{{ID: "door", Kind: plans.CriterionTest, Claim: "claim of door", Inputs: "inputs of door", Expected: "expected of door"}},
		Cards:    []plans.PlanCard{{Key: "integ", Role: kernel.RoleIntegration, Acceptance: []plans.PlanItem{{Criterion: "door", Text: "doors"}}}}}
}

// rowStates are the plan's rows as "id state repairs judgment blocker".
func (r *rig) rowStates(t *testing.T) []string {
	t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), r.plan())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, pp := range rows {
		out = append(out, strings.Join([]string{pp.ID, pp.State, strconv.Itoa(pp.Repairs), pp.Judgment, pp.Blocker}, " "))
	}
	return out
}

// The run of 2026-12-25, by construction: the judgment finds holdout-1's
// test and the criterion door's asserting what their claims do not say, and
// holdout-2's broken. Each test goes back to the prover, which wrote it,
// with no replan and no flag: the run asks the prover's next session, whose
// guide names each with its path, the reason and the recommendation. The
// tests filed again are judged again: door can pass, holdout-1 beyond its
// claim again climbs as a promise the cards contradict, and holdout-2
// broken again stays stored with its blocker, which opens it at the gate
// without a blind try. No test goes back twice.
func TestATestAtFaultGoesBackToTheProverOnce(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.watch()
	r.seedPlan(repairPlan(), "done", promise(1, "todo_note", false), promise(2, "board_size", false), promise(3, "key_log", false))
	r.proverTask()
	entries := []factoryd.FiledProof{filingEntry("door", "TestDoor"), filingEntry("todo_note", "TestTodo_note"), filingEntry("board_size", "TestBoard_size"), filingEntry("key_log", "TestKey_log")}
	r.file(entries)
	r.cluster.script(runs(proofLines(failedRun(t, "door", "TestDoor", "want 200, got 201"), failedRun(t, "holdout-1", "TestTodo_note", "want no space"),
		failedRun(t, "holdout-2", "TestBoard_size", "no such file"), failedRun(t, "holdout-3", "TestKey_log", "undefined: keys.Log"))))
	r.gateway.answer(`{"proofs":[` +
		`{"proof":"holdout-1","judgment":"cannot_pass","blocker":"beyond_the_claim","reason":"The test writes a space before the class marker, and the claim names no space.","recommendation":"Write the input without the space."},` +
		`{"proof":"holdout-2","judgment":"cannot_pass","blocker":"broken_test","reason":"The test reads a file it never writes.","recommendation":"Write the file first."},` +
		`{"proof":"holdout-3","judgment":"can_pass","reason":"The log card adds keys.Log."},` +
		`{"proof":"door","judgment":"cannot_pass","blocker":"beyond_the_claim","reason":"The test asserts a 201 the claim does not name.","recommendation":"Assert the 200 the claim names."}]}`)
	if got := r.runFiled(); got != (activityio.FiledRun{Again: true}) {
		t.Fatalf("the run at main = %+v, want Again: three tests went back to the prover", got)
	}
	want := []string{"todo_note okayed 1 cannot_pass beyond_the_claim", "board_size okayed 1 cannot_pass broken_test", "key_log stored 0 can_pass ", "door okayed 1 cannot_pass beyond_the_claim"}
	if got := r.rowStates(t); !slices.Equal(got, want) {
		t.Fatalf("rows after the judgment = %q, want %q", got, want)
	}
	sent, err := r.pg.TaskEventsOfKind(ctx, r.plan(), kernel.EventProofsSentBack, 10)
	if err != nil || len(sent) != 1 || detailJSON(sent[0]) != `{"proofs":["holdout-1","holdout-2","door"],"revision":1}` {
		t.Fatalf("proofs_sent_back = %+v, %v; want one naming holdout-1, holdout-2 and door", sent, err)
	}
	judged := r.judgedEvents(t)
	if len(judged) != 1 || detailJSON(judged[0]) != `{"climbs":[],"judged":[{"blocker":"beyond_the_claim","judgment":"cannot_pass","proof":"holdout-1"},`+
		`{"blocker":"broken_test","judgment":"cannot_pass","proof":"holdout-2"},{"blocker":"","judgment":"can_pass","proof":"holdout-3"},`+
		`{"blocker":"beyond_the_claim","judgment":"cannot_pass","proof":"door"}],"revision":1}` {
		t.Fatalf("proofs_judged = %+v, want one that climbs nothing and replans nothing", judged)
	}
	if p := r.planTask(t); p.Status != "done" {
		t.Fatalf("the plan is %s, want done: door went to the prover, not the planner", p.Status)
	}
	if err := r.monitor().Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if open, err := r.pg.CasesOf(ctx, r.plan()); err != nil || len(open) != 0 {
		t.Fatalf("the plan's cases = %+v, %v; want none while its tests are back with the prover", open, err)
	}
	if tk, _, _ := r.pg.Task(ctx, r.prover()); tk.AgentSummary != "" {
		t.Fatalf("the prover's summary = %q, want none, so its next session runs", tk.AgentSummary)
	}

	s := r.filingSession()
	guide := r.podEnv(s.pod)["REPORT_GUIDE"]
	for _, w := range []string{"It owes the 3 listed below.",
		"The review model judged these filed tests against the plan's cards and sent them back:\n" +
			"- door: claim of door. Its test was at proofs/door/door_test.go. The review model found: The test asserts a 201 the claim does not name. It recommends: Assert the 200 the claim names.\n" +
			"- todo_note: claim of todo_note. Its test was at proofs/todo_note/todo_note_test.go. The review model found: The test writes a space before the class marker, and the claim names no space. It recommends: Write the input without the space.\n" +
			"- board_size: claim of board_size. Its test was at proofs/board_size/board_size_test.go. The review model found: The test reads a file it never writes. It recommends: Write the file first."} {
		if !strings.Contains(guide, w) {
			t.Errorf("the repair session's guide lacks %q:\n%s", w, guide)
		}
	}
	if got := r.file(entries[:3]); !slices.Equal(got.Filed, []string{"door", "todo_note", "board_size"}) || len(got.Findings) != 0 || len(got.Owed) != 0 {
		t.Fatalf("the filing again = %+v, want the three filed and nothing owed", got)
	}
	if err := s.end(); err != nil {
		t.Fatal(err)
	}
	r.cluster.script(runs(proofLines(failedRun(t, "door", "TestDoor", "want 200, got 404"), failedRun(t, "holdout-1", "TestTodo_note", "want no space"),
		failedRun(t, "holdout-2", "TestBoard_size", "no such file"))))
	r.gateway.answer(`{"proofs":[` +
		`{"proof":"holdout-1","judgment":"cannot_pass","blocker":"beyond_the_claim","reason":"The test still writes the space.","recommendation":"Drop the space."},` +
		`{"proof":"holdout-2","judgment":"cannot_pass","blocker":"broken_test","reason":"The test still reads a file it never writes.","recommendation":"Write the file first."},` +
		`{"proof":"door","judgment":"can_pass","reason":"The doors card serves the 200."}]}`)
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the run at main of the repair = %+v, want it done: no test goes back twice", got)
	}
	asked := r.gateway.asked()
	if len(asked) != 2 || strings.Contains(asked[1], `"id":"holdout-3"`) || !strings.Contains(asked[1], `"id":"door"`) || !strings.Contains(asked[1], `"id":"holdout-2"`) {
		t.Fatalf("model calls = %q, want a second that judges the three tests filed again alone", asked)
	}
	want = []string{"todo_note stored 1 cannot_pass beyond_the_claim", "board_size stored 1 cannot_pass broken_test", "key_log stored 0 can_pass ", "door stored 1 can_pass "}
	if got := r.rowStates(t); !slices.Equal(got, want) {
		t.Fatalf("rows after the second judgment = %q, want %q", got, want)
	}
	if sent, err := r.pg.TaskEventsOfKind(ctx, r.plan(), kernel.EventProofsSentBack, 10); err != nil || len(sent) != 1 {
		t.Fatalf("proofs_sent_back = %d, %v; want the first one alone", len(sent), err)
	}
	judged = r.judgedEvents(t)
	if len(judged) != 2 || detailJSON(judged[1]) != `{"climbs":["holdout-1"],"judged":[{"blocker":"beyond_the_claim","judgment":"cannot_pass","proof":"holdout-1","repairs":1},`+
		`{"blocker":"broken_test","judgment":"cannot_pass","proof":"holdout-2","repairs":1},{"blocker":"","judgment":"can_pass","proof":"door","repairs":1}],"revision":1}` {
		t.Fatalf("proofs_judged = %+v, want a second that climbs holdout-1 alone", judged)
	}
	if found := r.flagCases(t, "proof_cannot_pass"); len(found) != 1 || found[0].StateKey != "proof_cannot_pass|holdout-1" {
		t.Fatalf("cases = %+v, want one for holdout-1", found)
	}
	if p := r.planTask(t); p.Status != "done" {
		t.Fatalf("the plan is %s, want done", p.Status)
	}
}

// A judgment the pass runs for an ended prover, as one its activity lost
// to a deadline, sends the test back as the run's does, and the pass runs
// that prover again for it.
func TestThePassRunsTheEndedProverForATestItSentBack(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.seedPlan(stagePlan(), "done", promise(1, "todo_note", true))
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	r.proverTask()
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetTaskPlanRevision(ctx, r.prover(), 1); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(`{"proofs":[{"proof":"holdout-1","judgment":"cannot_pass","blocker":"beyond_the_claim","reason":"The test writes a space the claim does not name.","recommendation":"Drop the space."}]}`)
	r.pass()
	if got := r.rowStates(t); !slices.Equal(got, []string{"todo_note okayed 1 cannot_pass beyond_the_claim"}) {
		t.Fatalf("rows = %q, want todo_note back with the prover", got)
	}
	if got, _, err := r.pg.Task(ctx, r.prover()); err != nil || got.Status != "queued" {
		t.Fatalf("the prover = %s, %v; want it queued again", got.Status, err)
	}
	if step := r.step(r.plan(), "prover_again"); step == nil || step["prover"] != r.prover() {
		t.Fatalf("prover_again = %v, want the prover run again", step)
	}
}
