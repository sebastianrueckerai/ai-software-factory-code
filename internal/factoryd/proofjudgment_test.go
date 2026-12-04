package factoryd

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// judgedPlanTask is the prover tests' plan task on the coder class, whose
// review model is big.
func judgedPlanTask() Task {
	p := planTask()
	p.RequiredCapabilities = []string{policy.ClassCoder}
	return p
}

// storedRow is a criterion's stored row of kind test with its run at main.
func storedRow(idx int, id, result, output string) PlanProof {
	return PlanProof{Idx: idx, Round: 1, ID: id, Origin: ProofOriginCriterion, Criterion: id, State: ProofStored,
		Path: "proofs/" + id + "/" + id + "_test.go", Suite: "./proofs/" + id, Name: "Test" + id, Code: "package " + id, Result: result, Output: output}
}

// judgedRig is a runner of the done plan t-plan on the coder class with
// rows stored, its review model answering contents in turn.
func judgedRig(t *testing.T, contents []string, rows ...PlanProof) (*Runner, *fakeStore, *fakeLiteLLM) {
	t.Helper()
	r, _, store := newProverRunner(t, proverTask(), newFakeKube(), &fakeObjectStore{})
	if err := store.CreateTask(context.Background(), judgedPlanTask()); err != nil {
		t.Fatal(err)
	}
	seedProver(t, store, proverPlan())
	store.proofs = map[string][]PlanProof{"t-plan": rows}
	ll := &fakeLiteLLM{contents: contents}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	return r, store, ll
}

// judgedOf is plan t-plan's rows as "id judgment blocker flag".
func judgedOf(t *testing.T, store *fakeStore) []string {
	t.Helper()
	rows, err := store.PlanProofs(context.Background(), "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, pp := range rows {
		out = append(out, strings.Join([]string{pp.ID, pp.Judgment, pp.Blocker, pp.Flag}, " "))
	}
	return out
}

// One call on the review model of the plan's class judges every stored
// proof from the plan's cards and each proof's claim, test and run at
// main. can_pass clears the flag of a hold-out whose test did not build at
// main: it waits for a card's code. broken_test flags the test, so it opens
// at the gate without a blind try, and climbs nowhere. unclear changes
// nothing. One proofs_judged event names each proof by its id, a hold-out
// by its entry id, and never a hold-out's words.
func TestJudgeProofsStoresEachJudgment(t *testing.T) {
	hold := keyLog()
	hold.State, hold.Path, hold.Suite, hold.Name, hold.Code = ProofStored, "proofs/key_log/key_log_test.go", "./proofs/key_log", "TestKeyLog", "package key_log"
	hold.Result, hold.Output, hold.Flag = proofMissing, "undefined: keys.Log", ProofFlagUnrunnable
	calm := storedRow(3, "reads_calm", proofPassed, "ok")
	answer := `{"proofs":[` +
		`{"proof":"size_bound","judgment":"can_pass","reason":"The sizes card adds the bound to POST /api/sizes."},` +
		`{"proof":"door","judgment":"cannot_pass","blocker":"broken_test","reason":"The test posts to /door, a path no card serves.","recommendation":"Post to /doors/1/open as the criterion says."},` +
		`{"proof":"reads_calm","judgment":"unclear","reason":"No card names the sizes page."},` +
		`{"proof":"holdout-4","judgment":"can_pass","reason":"The foundation card adds the keys package."}]}`
	r, store, ll := judgedRig(t, []string{answer}, storedRow(1, "size_bound", proofFailed, redMessage), storedRow(2, "door", proofFailed, redMessage), calm, hold)
	if err := r.judgeProofs(context.Background(), judgedPlanTask()); err != nil {
		t.Fatal(err)
	}
	want := []string{"size_bound can_pass  ", "door cannot_pass broken_test unrunnable", "reads_calm unclear  ", "key_log can_pass  "}
	if got := judgedOf(t, store); !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	if len(ll.chats) != 1 || ll.chats[0]["model"] != "big" || !slices.Equal(ll.purposes, []string{"review"}) {
		t.Fatalf("chats %d, purposes %v; want one review call on big", len(ll.chats), ll.purposes)
	}
	in := userMessage(ll.chats[0])
	for _, want := range []string{"Lay out internal/server.New", `"code":"package door"`, `"output":"Failed\nwant 400, got 404"`, `"result_means":"the test failed"`,
		`"id":"holdout-4"`, `"result_means":"the report holds no test of that name, as when the package does not build"`, `"flagged":true`} {
		if !strings.Contains(in, want) {
			t.Fatalf("the judgment's input lacks %s: %s", want, in)
		}
	}
	events := planEvents(store, EventProofsJudged)
	if len(events) != 1 {
		t.Fatalf("proofs_judged = %+v, want one", events)
	}
	if got, want := string(mustJSON(events[0].Detail)), `{"climbs":[],"judged":[{"blocker":"","judgment":"can_pass","proof":"size_bound"},`+
		`{"blocker":"broken_test","judgment":"cannot_pass","proof":"door"},{"blocker":"","judgment":"unclear","proof":"reads_calm"},`+
		`{"blocker":"","judgment":"can_pass","proof":"holdout-4"}]}`; got != want {
		t.Fatalf("proofs_judged = %s, want %s", got, want)
	}
	if p := store.tasks["t-plan"]; p.Status != "done" {
		t.Fatalf("the plan is %s, want done: nothing goes back to the planner", p.Status)
	}
}

// The hold-out of #2442 as a replay: the extra promise "no Go file holds a
// Go version" failed at main, as a proof must, and 8 files matched that no
// card of the plan changes. The review model judges it cannot pass. The
// planner never sees a hold-out, so it climbs: the proofs_judged event
// raises the flag proof_cannot_pass on the done plan, and the monitor
// opens one case for it, keyed by its entry id, whose facts carry the
// promise, the run at main, the judgment and the recommendation, and which
// skips rung 1 for the project agent. Only the case's face, which the
// human reads, quotes the promise, as the hold-out's own page did: the
// event and the plan's timeline name it by its entry id. A second
// judgement calls no model and records nothing again.
func TestJudgeProofsClimbsAHoldoutTheCardsCannotMeet(t *testing.T) {
	ctx := context.Background()
	hold := PlanProof{Idx: 4, Round: 1, ID: "no_go_pin", Origin: ProofOriginHoldout, Claim: "No Go file holds a Go version", State: ProofStored,
		Path: "proofs/no_go_pin/no_go_pin_test.go", Suite: "./proofs/no_go_pin", Name: "TestNoGoPin", Code: "package no_go_pin",
		Result: proofFailed, Output: "8 files match: go.mod, Dockerfile, ..."}
	answer := `{"proofs":[{"proof":"holdout-4","judgment":"cannot_pass","blocker":"outside_the_plan",` +
		`"reason":"At main 8 files hold a Go version, and no card of the plan changes them.","recommendation":"Add a card that moves the 8 files to the pin."}]}`
	r, store, ll := judgedRig(t, []string{answer}, hold)
	if err := r.judgeProofs(ctx, judgedPlanTask()); err != nil {
		t.Fatal(err)
	}
	if got, want := judgedOf(t, store), []string{"no_go_pin cannot_pass outside_the_plan "}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	events := planEvents(store, EventProofsJudged)
	if len(events) != 1 {
		t.Fatalf("proofs_judged = %+v, want one", events)
	}
	if got, want := string(mustJSON(events[0].Detail)), `{"climbs":["holdout-4"],"judged":[{"blocker":"outside_the_plan","judgment":"cannot_pass","proof":"holdout-4"}]}`; got != want {
		t.Fatalf("proofs_judged = %s, want %s", got, want)
	}
	if p := store.tasks["t-plan"]; p.Status != "done" || len(replanSteps(t, r, "t-plan")) != 0 {
		t.Fatalf("the plan is %s with a replan step: a hold-out never goes to the planner", p.Status)
	}
	m := &Monitor{Store: store, Runner: r, Policy: func() policy.Tree { return r.cfg.Policy().Tree }}
	if err := m.card(ctx, "t-plan"); err != nil {
		t.Fatalf("card: %v", err)
	}
	cases, _ := store.CasesOf(ctx, "t-plan")
	if len(cases) != 1 || cases[0].Kind != CaseMonitorFlag || cases[0].StateKey != "proof_cannot_pass|holdout-4" {
		t.Fatalf("cases = %+v, want one proof_cannot_pass flag keyed by holdout-4", cases)
	}
	facts := cases[0].Facts
	happened := "It failed at main, as a proof must before the work. The review model judged that the plan's cards cannot make it pass: " +
		"it needs a change in code that no card of the plan changes."
	for k, want := range map[string]string{
		"flag":           "proof_cannot_pass",
		"promise":        "The extra promise: “No Go file holds a Go version”.",
		"happened":       happened,
		"found":          "The review model found: At main 8 files hold a Go version, and no card of the plan changes them.",
		"recommendation": "Add a card that moves the 8 files to the pin.",
		"judgment": "The extra promise: “No Go file holds a Go version”. " + happened +
			" The review model found: At main 8 files hold a Go version, and no card of the plan changes them." +
			" It recommends: Add a card that moves the 8 files to the pin. Its output at main ends:\n8 files match: go.mod, Dockerfile, ...",
	} {
		if got, _ := facts[k].(string); got != want {
			t.Errorf("fact %s = %q, want %q", k, got, want)
		}
	}
	if r.rungOneJudges(judgedPlanTask(), cases[0], CaseFacts{}) {
		t.Error("rung 1 judges the flag; want the project agent first, a model judged it already")
	}
	if err := r.judgeProofs(ctx, judgedPlanTask()); err != nil {
		t.Fatal(err)
	}
	if len(ll.chats) != 1 || len(planEvents(store, EventProofsJudged)) != 1 {
		t.Fatalf("after the retry: %d calls, %d events; want one each", len(ll.chats), len(planEvents(store, EventProofsJudged)))
	}
	tl := objGet(r.objects.(*fakeObjectStore), "sessions/t-plan/timeline.jsonl")
	for _, b := range [][]byte{mustJSON(planEvents(store, EventProofsJudged)), tl} {
		if strings.Contains(string(b), "Go version") || strings.Contains(string(b), "no_go_pin") {
			t.Fatalf("the judgment's record names the hold-out's words: %s", b)
		}
	}
}

// A criterion the cards cannot meet goes back to its writer, the
// planner: one replan of the done plan, asked by factoryd, whose comment
// is the judgment's finding, and the plan is queued again. Nothing climbs.
func TestJudgeProofsSendsACriterionTheCardsCannotMeetToThePlanner(t *testing.T) {
	ctx := context.Background()
	r, store, _ := replanRig(t, "done", 0)
	p := store.tasks["p"]
	p.RequiredCapabilities = []string{policy.ClassCoder}
	store.tasks["p"] = p
	if _, err := store.AddPlanRevision(ctx, "p", mustJSON(proverPlan()), "sha-1"); err != nil {
		t.Fatal(err)
	}
	store.proofs = map[string][]PlanProof{"p": {storedRow(1, "size_bound", proofFailed, redMessage)}}
	ll := &fakeLiteLLM{contents: []string{`{"proofs":[{"proof":"size_bound","judgment":"cannot_pass","blocker":"contradicts_the_plan",` +
		`"reason":"The sizes card stores every size, also one over the bound","recommendation":"Make the sizes card refuse a size over the bound."}]}`}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	if err := r.judgeProofs(ctx, store.tasks["p"]); err != nil {
		t.Fatal(err)
	}
	finding := "After the prover's tests ran at main, the review model judged them against this plan's cards. The cards cannot meet these criteria:\n" +
		"- size_bound (contradicts_the_plan): The sizes card stores every size, also one over the bound. It recommends: Make the sizes card refuse a size over the bound.\n" +
		"Change the cards so that they meet each criterion, or change the criterion."
	want := []ReplanStep{{Origin: ReplanPerson, By: FactoryDecider, Comment: finding, Revision: 1, Time: replanAt}}
	if got := replanSteps(t, r, "p"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan's replan steps %+v, want %+v", got, want)
	}
	if p := store.tasks["p"]; p.Status != "queued" {
		t.Fatalf("the plan is %s, want queued for its planner", p.Status)
	}
	var judged []Event
	for _, e := range store.events {
		if e.TaskID == "p" && e.Kind == EventProofsJudged {
			judged = append(judged, e)
		}
	}
	if len(judged) != 1 {
		t.Fatalf("proofs_judged = %+v, want one", judged)
	}
	if got, want := string(mustJSON(judged[0].Detail)), `{"climbs":[],"judged":[{"blocker":"contradicts_the_plan","judgment":"cannot_pass","proof":"size_bound"}],"replanned":true}`; got != want {
		t.Fatalf("proofs_judged = %s, want %s", got, want)
	}
}

// A criterion of a plan that takes no replan, one its human closed, climbs
// as a hold-out does, and the event says why.
func TestJudgeProofsClimbsACriterionWhenThePlanTakesNoReplan(t *testing.T) {
	ctx := context.Background()
	r, store, _ := replanRig(t, "closed", 0)
	p := store.tasks["p"]
	p.RequiredCapabilities = []string{policy.ClassCoder}
	store.tasks["p"] = p
	if _, err := store.AddPlanRevision(ctx, "p", mustJSON(proverPlan()), "sha-1"); err != nil {
		t.Fatal(err)
	}
	store.proofs = map[string][]PlanProof{"p": {storedRow(1, "size_bound", proofFailed, redMessage)}}
	ll := &fakeLiteLLM{contents: []string{`{"proofs":[{"proof":"size_bound","judgment":"cannot_pass","blocker":"outside_the_plan",` +
		`"reason":"No card changes the store.","recommendation":"Add a card that changes the store."}]}`}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	if err := r.judgeProofs(ctx, store.tasks["p"]); err != nil {
		t.Fatal(err)
	}
	var detail map[string]any
	for _, e := range store.events {
		if e.TaskID == "p" && e.Kind == EventProofsJudged {
			detail = e.Detail
		}
	}
	if got, want := string(mustJSON(detail)), `{"climbs":["size_bound"],"judged":[{"blocker":"outside_the_plan","judgment":"cannot_pass","proof":"size_bound"}],`+
		`"replan_refused":"Plan #10 is closed: a person closed it. File a new card or plan for the change."}`; got != want {
		t.Fatalf("proofs_judged = %s, want %s", got, want)
	}
}

// Rows judged before a crash, with no proofs_judged event, settle on the
// retry with no model call.
func TestJudgeProofsSettlesJudgedRowsWithoutACall(t *testing.T) {
	row := storedRow(1, "size_bound", proofFailed, redMessage)
	row.Judgment, row.JudgmentReason = JudgmentCanPass, "The sizes card adds the bound."
	r, store, ll := judgedRig(t, nil, row)
	if err := r.judgeProofs(context.Background(), judgedPlanTask()); err != nil {
		t.Fatal(err)
	}
	if len(ll.chats) != 0 || len(planEvents(store, EventProofsJudged)) != 1 {
		t.Fatalf("%d calls, %d events; want none and one", len(ll.chats), len(planEvents(store, EventProofsJudged)))
	}
}

// A call that fails leaves each row as its run at main stored it, and the
// plan's timeline says so; nothing is settled.
func TestJudgeProofsLeavesTheRowsWhenTheCallFails(t *testing.T) {
	r, store, ll := judgedRig(t, nil, storedRow(1, "size_bound", proofFailed, redMessage))
	ll.status = 500
	if err := r.judgeProofs(context.Background(), judgedPlanTask()); err != nil {
		t.Fatal(err)
	}
	if got, want := judgedOf(t, store), []string{"size_bound   "}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	if n := len(planEvents(store, EventProofsJudged)); n != 0 {
		t.Fatalf("proofs_judged events = %d, want none", n)
	}
	tl := string(objGet(r.objects.(*fakeObjectStore), "sessions/t-plan/timeline.jsonl"))
	if !strings.Contains(tl, `"step":"proofs_not_judged"`) {
		t.Fatalf("the plan's timeline lacks proofs_not_judged: %s", tl)
	}
}

// The answer's own faults, each a line the ladder hands back: an entry for
// no proof of the input, a proof judged twice, a proof with no entry, and
// a blocker or a recommendation beside a judgment other than cannot_pass,
// or missing beside one.
func TestProofJudgmentAnswerFaults(t *testing.T) {
	in := proofJudgmentInput{Proofs: []judgedProof{{ID: "size_bound"}, {ID: "door"}}}
	a := ProofJudgmentAnswer{Proofs: []proofJudged{
		{Proof: "size_bound", Judgment: JudgmentCanPass, Blocker: BlockerOutside, Reason: "r"},
		{Proof: "nope", Judgment: JudgmentCannotPass, Blocker: BlockerBrokenTest, Reason: "r"},
		{Proof: "size_bound", Judgment: JudgmentUnclear, Reason: "r", Recommendation: "x"},
	}}
	want := []string{
		"proofs[0].blocker: set with cannot_pass alone",
		`proofs[1].proof: "nope" is no proof of the input`,
		"proofs[1].recommendation: set with cannot_pass alone",
		"proofs[2].proof: size_bound is judged twice",
		"proofs[2].recommendation: set with cannot_pass alone",
		"proofs: no entry for door",
	}
	if got := a.Faults(in); !slices.Equal(got, want) {
		t.Fatalf("Faults =\n%q\nwant\n%q", got, want)
	}
}

// The judgment as the drawer shows it beside a proof, one sentence a human
// reads, with the fact the review model found when it cannot pass.
func TestJudgedLine(t *testing.T) {
	for _, tc := range []struct {
		pp   PlanProof
		want string
	}{
		{PlanProof{}, ""},
		{PlanProof{Judgment: JudgmentCanPass, JudgmentReason: "r."}, "The review model judged that the plan's cards can make it pass."},
		{PlanProof{Judgment: JudgmentUnclear}, "The review model could not judge whether the plan's cards can make it pass."},
		{PlanProof{Judgment: JudgmentCannotPass, Blocker: BlockerContradicts, JudgmentReason: "The sizes card stores every size"},
			"The review model judged that the plan's cards cannot make it pass: a card of the plan makes its claim false. The sizes card stores every size."},
	} {
		if got := tc.pp.JudgedLine(); got != tc.want {
			t.Errorf("JudgedLine(%+v) = %q, want %q", tc.pp, got, tc.want)
		}
	}
}

// The flag proof_cannot_pass opens a case on a done plan, keyed by the
// proof's id, with the judgment's facts, and none on a failed or closed
// one. Its case takes the plan's replan although the plan is done, and
// every other flag of a done card does not.
func TestAProofCannotPassFlagOnADonePlan(t *testing.T) {
	facts := map[string]any{"promise": "p"}
	d := func(status string) CardDigest {
		return CardDigest{Head: DigestHead{Status: status}, judged: map[string]map[string]any{"holdout-4": facts}}
	}
	for status, ok := range map[string]bool{"done": true, "failed": false, "closed": false} {
		state, got, opens := flagCase(d(status), DigestFlag{"proof_cannot_pass", "holdout-4"})
		if opens != ok || ok && (state != "holdout-4" || !reflect.DeepEqual(got, facts)) {
			t.Errorf("on a %s plan: %q, %v, %t; want opens %t", status, state, got, opens, ok)
		}
	}
	if why := endedRefusal("done", endedAlso(CaseMonitorFlag, true, "proof_cannot_pass"), ActReplan); why != "" {
		t.Errorf("the flag's replan on a done plan is refused: %s", why)
	}
	if why := endedRefusal("done", endedAlso(CaseMonitorFlag, true, "issue_open_after_end"), ActReplan); why == "" {
		t.Error("another flag's replan on a done plan passes")
	}
	story := flagFaces()["proof_cannot_pass"].Story(Facts{Case: Case{Facts: map[string]any{
		"promise": "The extra promise: “No Go file holds a Go version”.", "happened": "It failed at main.", "found": "The review model found: 8 files match."}}})
	want := Story{Planned: "The extra promise: “No Go file holds a Go version”.", Happened: "It failed at main.", Left: "The review model found: 8 files match."}
	if story != want {
		t.Errorf("story = %+v, want %+v", story, want)
	}
}

// The judgment's input is code's: the plan's spec, outline and cards, and
// each proof with what its result means.
func TestJudgmentInputCarriesTheCardsAndEachProofsRun(t *testing.T) {
	p := proverPlan()
	p.Outline = []string{"round 2: the key log"}
	in := judgmentInput(p, []PlanProof{storedRow(1, "size_bound", proofNotRun, "the runner pod ran no test")})
	b, _ := json.Marshal(in)
	for _, want := range []string{`"outline":["round 2: the key log"]`, `"key":"foundation"`, `"key":"integration"`,
		`"result":"not run","result_means":"the factory could not start the run, so no test ran","output":"the runner pod ran no test"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the input lacks %s: %s", want, b)
		}
	}
}
