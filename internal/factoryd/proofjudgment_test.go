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
		`{"blocker":"","judgment":"can_pass","proof":"holdout-4"}],"revision":1}`; got != want {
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
	if got, want := string(mustJSON(events[0].Detail)), `{"climbs":["holdout-4"],"judged":[{"blocker":"outside_the_plan","judgment":"cannot_pass","proof":"holdout-4"}],"revision":1}`; got != want {
		t.Fatalf("proofs_judged = %s, want %s", got, want)
	}
	if p := store.tasks["t-plan"]; p.Status != "done" || len(replanSteps(t, r, "t-plan")) != 0 {
		t.Fatalf("the plan is %s with a replan step: a hold-out never goes to the planner", p.Status)
	}
	m := &Monitor{Store: store, Runner: r, Policy: func() policy.Tree { return r.cfg.Policy().Tree }}
	if err := m.card(ctx, "t-plan"); err != nil {
		t.Fatalf("card: %v", err)
	}
	cases := flagCases(t, store, "proof_cannot_pass")
	if len(cases) != 1 || cases[0].Kind != CaseMonitorFlag || cases[0].StateKey != "proof_cannot_pass|holdout-4" {
		t.Fatalf("cases = %+v, want one proof_cannot_pass flag keyed by holdout-4", cases)
	}
	facts := cases[0].Facts
	happened := "It failed at main, as a proof must before the work. The review model judged that the plan's cards cannot make it pass: " +
		"it needs a change in code that no card of the plan changes."
	for k, want := range map[string]string{
		"flag": "proof_cannot_pass",
		"judgment": "The extra promise: “No Go file holds a Go version”. " + happened +
			" The review model found: At main 8 files hold a Go version, and no card of the plan changes them." +
			" It recommends: Add a card that moves the 8 files to the pin. Its output at main ends:\n8 files match: go.mod, Dockerfile, ...",
	} {
		if got, _ := facts[k].(string); got != want {
			t.Errorf("fact %s = %q, want %q", k, got, want)
		}
	}
	for k, want := range map[string][]string{
		"promises":        {"The extra promise: “No Go file holds a Go version”."},
		"happened":        {happened},
		"found":           {"The review model found: At main 8 files hold a Go version, and no card of the plan changes them."},
		"recommendations": {"Add a card that moves the 8 files to the pin."},
	} {
		if got := factStrings(cases[0], k); !slices.Equal(got, want) {
			t.Errorf("fact %s = %q, want %q", k, got, want)
		}
	}
	if got, want := factsOf(cases[0]).Holdouts, []int{4}; !slices.Equal(got, want) {
		t.Errorf("holdouts = %v, want %v", got, want)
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
	if got, want := string(mustJSON(judged[0].Detail)), `{"climbs":[],"judged":[{"blocker":"contradicts_the_plan","judgment":"cannot_pass","proof":"size_bound"}],"replanned":true,"revision":1}`; got != want {
		t.Fatalf("proofs_judged = %s, want %s", got, want)
	}
}

// A later round judges the plan's proofs again: the prover's second
// filing drops each judgment, and because one judgment of this plan
// asked the planner already, the new cannot_pass climbs to the human
// instead of a second planner round.
func TestASecondRoundJudgesAgainAndAsksNoSecondPlannerRound(t *testing.T) {
	ctx := context.Background()
	r, store, _ := replanRig(t, "done", 0)
	p := store.tasks["p"]
	p.RequiredCapabilities = []string{policy.ClassCoder}
	store.tasks["p"] = p
	if _, err := store.AddPlanRevision(ctx, "p", mustJSON(proverPlan()), "sha-1"); err != nil {
		t.Fatal(err)
	}
	filing := []PlanProof{{Round: 1, ID: "size_bound", Origin: ProofOriginCriterion, Criterion: "size_bound",
		Path: "proofs/size_bound/size_bound_test.go", Suite: "./proofs/size_bound", Name: "TestSizeBound", Code: "package size_bound",
		Result: proofFailed, Output: redMessage}}
	file := func() {
		t.Helper()
		if err := store.FilePlanProofs(ctx, "p", filing); err != nil {
			t.Fatal(err)
		}
		if err := store.StorePlanProofs(ctx, "p"); err != nil {
			t.Fatal(err)
		}
	}
	file()
	ll := &fakeLiteLLM{content: `{"proofs":[{"proof":"size_bound","judgment":"cannot_pass","blocker":"contradicts_the_plan",` +
		`"reason":"The sizes card stores every size, also one over the bound","recommendation":"Make the sizes card refuse a size over the bound."}]}`}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	if err := r.judgeProofs(ctx, store.tasks["p"]); err != nil {
		t.Fatal(err)
	}
	// the planner's revision, and the prover's second round at main
	if _, err := store.AddPlanRevision(ctx, "p", mustJSON(proverPlan()), "sha-2"); err != nil {
		t.Fatal(err)
	}
	filing[0].Round = 2
	file()
	rows, err := store.PlanProofs(ctx, "p")
	if err != nil || len(rows) != 1 || rows[0].Judgment != "" {
		t.Fatalf("rows after the second filing = %+v, %v; want the row unjudged: its run at main is another", rows, err)
	}
	if err := r.judgeProofs(ctx, store.tasks["p"]); err != nil {
		t.Fatal(err)
	}
	if len(ll.chats) != 2 {
		t.Fatalf("calls = %d, want two: the second round judges the row again", len(ll.chats))
	}
	if got := replanSteps(t, r, "p"); len(got) != 1 {
		t.Fatalf("the plan's replan steps %+v, want the one round of the first judgment", got)
	}
	var judged []Event
	for _, e := range store.events {
		if e.TaskID == "p" && e.Kind == EventProofsJudged {
			judged = append(judged, e)
		}
	}
	if len(judged) != 2 {
		t.Fatalf("proofs_judged = %+v, want one for each round", judged)
	}
	want := `{"climbs":["size_bound"],"judged":[{"blocker":"contradicts_the_plan","judgment":"cannot_pass","proof":"size_bound"}],` +
		`"replan_spent":true,"revision":2}`
	if got := string(mustJSON(judged[1].Detail)); got != want {
		t.Fatalf("the second proofs_judged = %s, want %s", got, want)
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
		`"replan_refused":"Plan #10 is closed: a person closed it. File a new card or plan for the change.","revision":1}`; got != want {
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
	row := PlanProof{Idx: 4, Origin: ProofOriginHoldout, Claim: "No Go file holds a Go version", Result: proofFailed,
		Judgment: JudgmentCannotPass, Blocker: BlockerOutside, JudgmentReason: "No card changes the 8 files."}
	d := func(status string) CardDigest {
		return CardDigest{Head: DigestHead{Status: status}, judged: map[string]PlanProof{"holdout-4": row}}
	}
	for status, ok := range map[string]bool{"done": true, "failed": false, "closed": false} {
		state, got, opens := flagCase(d(status), DigestFlag{"proof_cannot_pass", "holdout-4"})
		if opens != ok || ok && (state != "holdout-4" || !reflect.DeepEqual(got, JudgedFacts([]PlanProof{row}))) {
			t.Errorf("on a %s plan: %q, %v, %t; want opens %t", status, state, got, opens, ok)
		}
	}
	if _, _, opens := flagCase(d("done"), DigestFlag{"proof_cannot_pass", "holdout-9"}); opens {
		t.Error("a flag whose proof no row holds opens a case")
	}
	if why := endedRefusal("done", endedAlso(CaseMonitorFlag, true, "proof_cannot_pass"), ActReplan); why != "" {
		t.Errorf("the flag's replan on a done plan is refused: %s", why)
	}
	if why := endedRefusal("done", endedAlso(CaseMonitorFlag, true, "issue_open_after_end"), ActReplan); why == "" {
		t.Error("another flag's replan on a done plan passes")
	}
	story := flagFaces()["proof_cannot_pass"].Story(Facts{Case: Case{Facts: map[string]any{
		"promises": []string{"The extra promise: “No Go file holds a Go version”."}, "happened": []string{"It failed at main."},
		"found": []string{"The review model found: 8 files match."}}}})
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

// Every proof of the plan its cards cannot make pass is a line of ONE
// case, not a case of its own: the proofs_judged event raises one
// proof_cannot_pass flag that names each proof, the monitor opens one
// case keyed by them all, and its facts carry each promise, each run at
// main with its judgment and each recommendation, with the hold-outs'
// row numbers for the drop.
func TestJudgeProofsOpensOneCaseForEveryProofThePlanCannotMeet(t *testing.T) {
	ctx := context.Background()
	pin := PlanProof{Idx: 4, Round: 1, ID: "no_go_pin", Origin: ProofOriginHoldout, Claim: "No Go file holds a Go version", State: ProofStored,
		Path: "proofs/no_go_pin/no_go_pin_test.go", Suite: "./proofs/no_go_pin", Name: "TestNoGoPin", Code: "package no_go_pin",
		Result: proofFailed, Output: "8 files match: go.mod, Dockerfile, ..."}
	log := PlanProof{Idx: 5, Round: 1, ID: "key_log", Origin: ProofOriginHoldout, Claim: "Every key turn lands in the log", State: ProofStored,
		Path: "proofs/key_log/key_log_test.go", Suite: "./proofs/key_log", Name: "TestKeyLog", Code: "package key_log",
		Result: proofMissing, Output: "undefined: keys.Log"}
	answer := `{"proofs":[` +
		`{"proof":"holdout-4","judgment":"cannot_pass","blocker":"outside_the_plan","reason":"At main 8 files hold a Go version, and no card of the plan changes them.",` +
		`"recommendation":"Add a card that moves the 8 files to the pin."},` +
		`{"proof":"holdout-5","judgment":"cannot_pass","blocker":"contradicts_the_plan","reason":"The log card writes no row for a key turn.",` +
		`"recommendation":"Make the log card write a row for every key turn."}]}`
	r, store, _ := judgedRig(t, []string{answer}, pin, log)
	if err := r.judgeProofs(ctx, judgedPlanTask()); err != nil {
		t.Fatal(err)
	}
	events := planEvents(store, EventProofsJudged)
	if len(events) != 1 {
		t.Fatalf("proofs_judged = %+v, want one", events)
	}
	m := &Monitor{Store: store, Runner: r, Policy: func() policy.Tree { return r.cfg.Policy().Tree }}
	if err := m.card(ctx, "t-plan"); err != nil {
		t.Fatalf("card: %v", err)
	}
	judged := flagCases(t, store, "proof_cannot_pass")
	if len(judged) != 1 || judged[0].StateKey != "proof_cannot_pass|holdout-4 holdout-5" {
		t.Fatalf("cases = %+v, want one case keyed by both proofs", judged)
	}
	facts := judged[0].Facts
	wantLines := []string{
		"The extra promise: “No Go file holds a Go version”. “No Go file holds a Go version”: It failed at main, as a proof must before the work. " +
			"The review model judged that the plan's cards cannot make it pass: it needs a change in code that no card of the plan changes. " +
			"The review model found: At main 8 files hold a Go version, and no card of the plan changes them. " +
			"It recommends: Add a card that moves the 8 files to the pin.",
		"The extra promise: “Every key turn lands in the log”. “Every key turn lands in the log”: At main its run found no test of its name, as when the test does not build. " +
			"The review model judged that the plan's cards cannot make it pass: a card of the plan makes its claim false. " +
			"The review model found: The log card writes no row for a key turn. " +
			"It recommends: Make the log card write a row for every key turn.",
	}
	if got := factStrings(judged[0], "lines"); !slices.Equal(got, wantLines) {
		t.Errorf("lines =\n%q\nwant\n%q", got, wantLines)
	}
	if got, want := factsOf(judged[0]).Holdouts, []int{4, 5}; !slices.Equal(got, want) {
		t.Errorf("holdouts = %v, want %v", got, want)
	}
	account, _ := facts["judgment"].(string)
	for _, want := range []string{"8 files match: go.mod, Dockerfile, ...", "undefined: keys.Log",
		"It recommends: Add a card that moves the 8 files to the pin.", "It recommends: Make the log card write a row for every key turn."} {
		if !strings.Contains(account, want) {
			t.Errorf("the case's account lacks %q:\n%s", want, account)
		}
	}
}

// The project agent settles a kept extra promise the plan's cards cannot
// meet by itself at full auto, with no human: its drop_promise on the ask
// takes the promise off the plan, as the human's drop of a proposal does,
// so the criteria gate neither runs its test nor waits for it, and the
// case ends. Below full auto an extra promise stays the human's, and the
// refusal names the hand up with drop_promise as the recommendation. A
// second press changes nothing.
func TestTheProjectAgentDropsAPromiseThePlanCannotMeet(t *testing.T) {
	row := func() PlanProof {
		return PlanProof{Idx: 4, Round: 1, ID: "no_go_pin", Origin: ProofOriginHoldout, Claim: "No Go file holds a Go version", State: ProofStored,
			Path: "proofs/no_go_pin/no_go_pin_test.go", Suite: "./proofs/no_go_pin", Name: "TestNoGoPin", Code: "package no_go_pin",
			Result: proofFailed, Output: "8 files match: go.mod, Dockerfile, ...", Judgment: JudgmentCannotPass, Blocker: BlockerOutside,
			JudgmentReason: "At main 8 files hold a Go version, and no card of the plan changes them.",
			Recommendation: "Add a card that moves the 8 files to the pin."}
	}
	rig := func(t *testing.T, level string) (*Runner, *fakeStore) {
		t.Helper()
		r, store, _, _, _ := newRetryRig(t)
		atLevel(t, r, level)
		plan := store.tasks["t-plan"]
		plan.Status = "done"
		store.tasks["t-plan"] = plan
		store.proofs = map[string][]PlanProof{"t-plan": {row()}}
		facts := JudgedFacts([]PlanProof{row()})
		facts["flag"] = "proof_cannot_pass"
		store.cases = []Case{{ID: 11, TaskID: "t-plan", Kind: CaseMonitorFlag, Status: CaseOpen,
			StateKey: "proof_cannot_pass|holdout-4", Problem: "the monitor flag proof_cannot_pass", Facts: facts}}
		return r, store
	}
	ctx := context.Background()
	r, store := rig(t, policy.AutonomyFullAuto)
	press := func() (ActResult, error) {
		return r.Act(ctx, ActInput{TaskID: "t-plan", CaseID: 11, By: ChatUser, Via: ViaChat, Rung: 2, Res: Resolution{Action: ActDropPromise}})
	}
	got, err := press()
	if err != nil {
		t.Fatalf("Act: %v", err)
	}
	if got.Case.Status != CaseResolved || got.Proposed {
		t.Fatalf("case %s, proposed %v; want the case resolved by the project agent", got.Case.Status, got.Proposed)
	}
	rows, err := store.PlanProofs(ctx, "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].State != ProofDropped {
		t.Fatalf("rows = %+v, want the hold-out dropped", rows)
	}
	// the gate neither runs the dropped promise nor waits for it
	p := testPlan()
	if runs := gateRuns(p, rows); slices.ContainsFunc(runs, func(c criterionRun) bool { return c.holdout() }) {
		t.Errorf("the gate runs the dropped promise: %+v", runs)
	}
	if due := proofsDue(p, rows); slices.ContainsFunc(due, func(d proofDue) bool { return d.holdout > 0 }) {
		t.Errorf("the dropped promise is still due: %+v", due)
	}
	var decided []Event
	for _, e := range store.events {
		if e.TaskID == "t-plan" && e.Kind == EventHoldoutDecided {
			decided = append(decided, e)
		}
	}
	if len(decided) != 1 || decided[0].Detail["verb"] != "drop" || decided[0].Detail["by"] != ChatUser {
		t.Fatalf("holdout_decided = %+v, want one drop by the project agent", decided)
	}
	if !strings.Contains(got.Text, "Took 1 extra promise off plan #1") {
		t.Errorf("the answer reads %q, want what it took off the plan", got.Text)
	}

	below, store2 := rig(t, policy.AutonomyAssisted)
	_, err = below.Act(ctx, ActInput{TaskID: "t-plan", CaseID: 11, By: ChatUser, Via: ViaChat, Rung: 2, Res: Resolution{Action: ActDropPromise}})
	if err == nil || !strings.Contains(err.Error(), "hand_up") || !strings.Contains(err.Error(), ActDropPromise) {
		t.Fatalf("below full auto: %v; want a refusal that names the hand up with drop_promise", err)
	}
	if rows, _ := store2.PlanProofs(ctx, "t-plan"); rows[0].State != ProofStored {
		t.Fatalf("below full auto the promise is %s, want it kept", rows[0].State)
	}
}

// The drop is offered on the ask of a proof the plan's cards cannot
// make pass that names an extra promise, and refused on every other ask.
func TestDropPromiseIsOfferedOnTheJudgmentsAskAlone(t *testing.T) {
	drop, ok := ActionByName(ActDropPromise)
	if !ok {
		t.Fatal("the action table holds no drop_promise")
	}
	for _, tc := range []struct {
		name   string
		facts  CaseFacts
		refuse string
	}{
		{"the judgment's ask with an extra promise", CaseFacts{Kind: CaseMonitorFlag, Flag: "proof_cannot_pass", Holdouts: []int{4}}, ""},
		{"the judgment's ask with none", CaseFacts{Kind: CaseMonitorFlag, Flag: "proof_cannot_pass"}, "names no extra promise"},
		{"another flag", CaseFacts{Kind: CaseMonitorFlag, Flag: "proofs_missing", Holdouts: []int{4}}, "is no such ask"},
	} {
		why := drop.Applies(tc.facts, Resolution{Action: ActDropPromise})
		if tc.refuse == "" && why != "" || tc.refuse != "" && !strings.Contains(why, tc.refuse) {
			t.Errorf("%s: %q, want %q", tc.name, why, tc.refuse)
		}
	}
	f := Facts{CaseFacts: CaseFacts{Kind: CaseMonitorFlag, Flag: "proof_cannot_pass", Holdouts: []int{4}, Autonomy: policy.AutonomyFullAuto},
		Case: Case{Kind: CaseMonitorFlag, Facts: map[string]any{"flag": "proof_cannot_pass", "promises": []string{"The extra promise: “x”."}}}}
	if answers := FlagFaces["proof_cannot_pass"].Answers(f); !slices.Contains(answers, ActDropPromise) {
		t.Errorf("the ask offers %v, want drop_promise among them", answers)
	}
	if ask := FlagFaces["proof_cannot_pass"].Ask(f); ask != "The plan's cards cannot make one of its tests pass. How should the plan go on?" {
		t.Errorf("one proof asks %q", ask)
	}
	two := f
	two.Case.Facts = map[string]any{"flag": "proof_cannot_pass", "promises": []string{"The extra promise: “x”.", "The promise: “y”."}}
	if ask := FlagFaces["proof_cannot_pass"].Ask(two); ask != "The plan's cards cannot make 2 of its tests pass. How should the plan go on?" {
		t.Errorf("two proofs ask %q", ask)
	}
	// with no extra promise to drop the ask names its one way
	noDrop := f
	noDrop.Holdouts = nil
	if ask := FlagFaces["proof_cannot_pass"].Ask(noDrop); ask != "The plan's cards cannot make one of its tests pass. Send the plan back to the planner?" {
		t.Errorf("a criterion alone asks %q", ask)
	}
}

// flagCases are plan t-plan's cases of monitor flag flag.
func flagCases(t *testing.T, store *fakeStore, flag string) []Case {
	t.Helper()
	cases, err := store.CasesOf(context.Background(), "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(cases, func(c Case) bool { return c.Facts["flag"] != flag })
}
