package proofs_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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
		"The review model sent these filed tests back:\n" +
			"- door: Its test, at proofs/door/door_test.go, read:\n```\npackage door\n\nimport \"testing\"\n\nfunc TestDoor(t *testing.T) {}\n```\n" +
			"The review model found: The test asserts a 201 the claim does not name.\nIt recommends: Assert the 200 the claim names.\n" +
			"- todo_note: Its test, at proofs/todo_note/todo_note_test.go, read:\n```\npackage todo_note\n\nimport \"testing\"\n\nfunc TestTodo_note(t *testing.T) {}\n```\n" +
			"The review model found: The test writes a space before the class marker, and the claim names no space.\nIt recommends: Write the input without the space.\n" +
			"- board_size: Its test, at proofs/board_size/board_size_test.go, read:\n```\npackage board_size\n\nimport \"testing\"\n\nfunc TestBoard_size(t *testing.T) {}\n```\n" +
			"The review model found: The test reads a file it never writes.\nIt recommends: Write the file first."} {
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
	if found := r.flagCases(t, "proof_cannot_pass"); len(found) != 1 || found[0].StateKey != "proof_cannot_pass|holdout-1#1" {
		t.Fatalf("cases = %+v, want one for holdout-1 after its repair", found)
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

// returnNote is the project agent's note of the run of 2026-12-25 on the
// test of holdout 1, which sends ids of its own the route never takes.
const returnNote = "The route makes its ids itself and the promise names no client ids: check the test against main."

// The run of 2026-12-25, by construction: the judgment names holdout-1's
// test, which sends ids of its own, one the cards contradict, and the
// human, blind to the test, sends it back to its writer with a note: a
// press with no note is refused, the press names every extra promise of
// the ask, and the answer that names holdout 1 sends its test back and
// ends the ask with holdout 2 as it is. No flag comes while the test is
// with the prover. The ended prover runs again once, though it ran owed for the
// revision already, and its guide holds the test's code, the finding and
// the note, the claim once. The refiled test is judged again, alone,
// contradicts the plan again and asks again on a key of its repair, where
// the human's press sends it back no second time.
func TestAnAnswerSendsATestBackToItsProverWithItsNote(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.watch()
	r.seedPlan(stagePlan(), "done", promise(1, "add_node", false), promise(2, "parse", false))
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	r.proverTask()
	entries := []factoryd.FiledProof{filingEntry("add_node", "TestAdd_node"), filingEntry("parse", "TestParse")}
	r.file(entries)
	r.cluster.script(runs(proofLines(failedRun(t, "holdout-1", "TestAdd_node", "want ids a and b"), failedRun(t, "holdout-2", "TestParse", "want 3 nodes"))))
	r.gateway.answer(`{"proofs":[` +
		`{"proof":"holdout-1","judgment":"cannot_pass","blocker":"contradicts_the_plan","reason":"The route makes its own ids, and the test asserts ids a and b.","recommendation":"Make the route take client ids."},` +
		`{"proof":"holdout-2","judgment":"cannot_pass","blocker":"outside_the_plan","reason":"No card changes parse.go.","recommendation":"Add a card for parse.go."}]}`)
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the run at main = %+v, want it done: neither test is at fault by the judgment", got)
	}
	found := r.flagCases(t, "proof_cannot_pass")
	if len(found) != 1 || found[0].StateKey != "proof_cannot_pass|holdout-1 holdout-2" {
		t.Fatalf("cases = %+v, want one for both extra promises", found)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetTaskPlanRevision(ctx, r.prover(), 1); err != nil {
		t.Fatal(err)
	}
	if err := (&factoryd.Timeline{Objects: r.objects}).Append(ctx, r.plan(), "prover_again", map[string]any{"prover": r.prover(), "revision": 1, "owed": true}); err != nil {
		t.Fatal(err)
	}
	ask, _ := cases.AnswerOf(cases.ActReturnTest)
	if _, err := ask.Press(cases.Facts{CaseFacts: cases.FactsOf(found[0])}, nil, ""); err == nil || err.Error() != "What to check is empty: What the test's writer should check in its test" {
		t.Fatalf("a press with no note = %v, want it refused with the field's hint", err)
	}
	press, err := ask.Press(cases.Facts{CaseFacts: cases.FactsOf(found[0])}, map[string]string{"note": returnNote}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := cases.DropHoldouts(press.Args); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("the press names %v, want every extra promise of the ask", got)
	}
	res, err := r.runner.Act(ctx, factoryd.ActInput{TaskID: r.plan(), CaseID: found[0].ID, By: "sebastian", Rung: 3, Res: press})
	sent := fmt.Sprintf("Sent 2 tests of plan #%d back to the prover: holdout 1 \"claim of add_node\" and holdout 2 \"claim of parse\". "+
		"It writes them again with the note, and the review model judges them again.", r.planTask(t).IssueNumber)
	if err != nil || len(res.Did) != 1 || res.Did[0].Result != sent {
		t.Fatalf("the answer = %+v, %v; want %q", res.Did, err, sent)
	}
	want := []string{"add_node okayed 1 cannot_pass contradicts_the_plan", "parse okayed 1 cannot_pass outside_the_plan"}
	if got := r.rowStates(t); !slices.Equal(got, want) {
		t.Fatalf("rows after the answer = %q, want %q", got, want)
	}
	if rows := r.filedRows(); rows["add_node"].ReturnNote != returnNote || rows["parse"].ReturnNote != returnNote {
		t.Fatalf("notes = %q and %q, want the answer's on both", rows["add_node"].ReturnNote, rows["parse"].ReturnNote)
	}
	back, err := r.pg.TaskEventsOfKind(ctx, r.plan(), kernel.EventProofsSentBack, 10)
	if err != nil || len(back) != 1 || detailJSON(back[0]) != `{"by":"sebastian","proofs":["holdout-1","holdout-2"],"revision":1}` {
		t.Fatalf("proofs_sent_back = %+v, %v; want one naming holdout-1 and its sender", back, err)
	}
	ended, err := r.pg.CaseByID(ctx, found[0].ID)
	if err != nil || ended.Status != cases.CaseResolved || ended.Resolution == nil || ended.Resolution.Action != cases.ActReturnTest {
		t.Fatalf("the ask = %+v, %v; want it resolved with return_test", ended, err)
	}
	if again := r.flagCases(t, "proof_cannot_pass"); len(again) != 1 {
		t.Fatalf("cases = %+v, want the ended one alone while the test is with the prover", again)
	}

	r.pass()
	if got, _, err := r.pg.Task(ctx, r.prover()); err != nil || got.Status != "queued" {
		t.Fatalf("the prover = %s, %v; want it queued again for the test that came back", got.Status, err)
	}
	if step := r.step(r.plan(), "prover_again"); step == nil || step["prover"] != r.prover() || step["owed"] != true {
		t.Fatalf("prover_again = %v, want the prover run again", step)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"queued"}, "done"); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if got, _, _ := r.pg.Task(ctx, r.prover()); got.Status != "done" {
		t.Fatalf("the prover = %s, want it done: one send-back runs it once", got.Status)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"done"}, "running"); err != nil {
		t.Fatal(err)
	}

	s := r.filingSession()
	guide := r.podEnv(s.pod)["REPORT_GUIDE"]
	block := "These filed tests came back to you with a note:\n" +
		"- add_node: Its test, at proofs/add_node/add_node_test.go, read:\n```\npackage add_node\n\nimport \"testing\"\n\nfunc TestAdd_node(t *testing.T) {}\n```\n" +
		"The review model found: The route makes its own ids, and the test asserts ids a and b.\n" +
		"The note: " + returnNote + "\n" +
		"- parse: Its test, at proofs/parse/parse_test.go, read:\n```\npackage parse\n\nimport \"testing\"\n\nfunc TestParse(t *testing.T) {}\n```\n" +
		"The review model found: No card changes parse.go.\n" +
		"The note: " + returnNote
	if !strings.Contains(guide, block) || strings.Count(guide, "claim of add_node") != 1 || strings.Contains(guide, "The review model sent these filed tests back:") {
		t.Fatalf("the guide = %s\nwant the block %q and the claim once", guide, block)
	}
	if got := r.file(entries); !slices.Equal(got.Filed, []string{"add_node", "parse"}) || len(got.Owed) != 0 {
		t.Fatalf("the filing again = %+v, want both filed and nothing owed", got)
	}
	if err := s.end(); err != nil {
		t.Fatal(err)
	}
	r.cluster.script(runs(proofLines(failedRun(t, "holdout-1", "TestAdd_node", "want ids a and b"), failedRun(t, "holdout-2", "TestParse", "want 3 nodes"))))
	r.gateway.answer(`{"proofs":[{"proof":"holdout-1","judgment":"cannot_pass","blocker":"contradicts_the_plan","reason":"The test still asserts ids a and b.","recommendation":"Make the route take client ids."},` +
		`{"proof":"holdout-2","judgment":"can_pass","reason":"The parse card reads three nodes."}]}`)
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the run at main of the repair = %+v, want it done", got)
	}
	if asked := r.gateway.asked(); len(asked) != 2 || !strings.Contains(asked[1], `"id":"holdout-1"`) || !strings.Contains(asked[1], `"id":"holdout-2"`) {
		t.Fatalf("model calls = %q, want a second that judges both refiled tests", asked)
	}
	want = []string{"add_node stored 1 cannot_pass contradicts_the_plan", "parse stored 1 can_pass "}
	if got := r.rowStates(t); !slices.Equal(got, want) {
		t.Fatalf("rows after the second judgment = %q, want %q", got, want)
	}
	asks := r.flagCases(t, "proof_cannot_pass")
	if len(asks) != 2 || asks[1].StateKey != "proof_cannot_pass|holdout-1#1" || asks[1].Status == cases.CaseResolved {
		t.Fatalf("cases = %+v, want a second, live, for holdout-1 after its repair", asks)
	}
	second := cases.Facts{CaseFacts: cases.FactsOf(asks[1])}
	statement, err := r.runner.RungTwoStatement(ctx, asks[1].ID, r.pg)
	if err != nil || factoryd.StatementOffers(statement, cases.ActReturnTest) {
		t.Fatalf("the second ask's statement = %q, %v; want no return_test, as its only promise went back once", statement, err)
	}
	if face := factoryd.FaceOf(asks[1], second); slices.ContainsFunc(slices.Concat(face.Answers, face.More), func(a cases.Answer) bool { return a.Action == cases.ActReturnTest }) {
		t.Fatalf("the second ask's face = %+v, want no answer that returns the test", face)
	}
	again, err := ask.Press(second, map[string]string{"note": "Check it once more."}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.runner.Act(ctx, factoryd.ActInput{TaskID: r.plan(), CaseID: asks[1].ID, By: "sebastian", Rung: 3, Res: again})
	if refusal := "no extra promise of this ask has a stored test that never went back to the prover, so none goes back: send the plan back (`replan`) or drop the promises (`drop_promise`)"; err == nil || !strings.HasPrefix(err.Error(), refusal) {
		t.Fatalf("the second send-back = %v, want the refusal %q", err, refusal)
	}
}

// A prover whose one test went back ends its next session with no filing:
// its run ends Unproved, the one owed proof, none stored, counted as in
// repair.
func TestAProverWhoseTestWentBackEndsUnprovedWithItCounted(t *testing.T) {
	r, _ := newProverRig(t)
	r.watch()
	r.seedPlan(repairPlan(), "done")
	r.proverTask()
	r.file([]factoryd.FiledProof{filingEntry("door", "TestDoor")})
	r.cluster.script(runs(proofLines(failedRun(t, "door", "TestDoor", "want 200, got 201"))))
	r.gateway.answer(`{"proofs":[{"proof":"door","judgment":"cannot_pass","blocker":"beyond_the_claim","reason":"The test asserts a 201 the claim does not name.","recommendation":"Assert the 200 the claim names."}]}`)
	if got := r.runFiled(); got != (activityio.FiledRun{Again: true}) {
		t.Fatalf("the run at main = %+v, want Again", got)
	}
	s := r.filingSession()
	if err := s.end(); err != nil {
		t.Fatal(err)
	}
	var got activityio.ReportResult
	if err := s.val.Get(&got); err != nil {
		t.Fatal(err)
	}
	if want := (activityio.ReportResult{Unproved: &activityio.Unproved{Why: "the session ended with its last message and filed no tests", Owed: 1, Repairing: 1}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
}
