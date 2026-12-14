package proofs_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestTheJudgmentStoresEachJudgment(t *testing.T) {
	hold := holdout(1, "key_log", "Every key turn lands in the log")
	hold.Result, hold.Output, hold.Flag = "missing", "undefined: keys.Log", factoryd.ProofFlagUnrunnable
	r := judgedRig(t, "done", []factoryd.PlanProof{stored("size_bound", "failed", redMessage), stored("door", "failed", redMessage), stored("reads_calm", "passed", "ok")}, hold)
	r.gateway.answer(`{"proofs":[` +
		`{"proof":"size_bound","judgment":"can_pass","reason":"The sizes card adds the bound to POST /api/sizes."},` +
		`{"proof":"door","judgment":"cannot_pass","blocker":"broken_test","reason":"The test posts to /door, a path no card serves.","recommendation":"Post to /doors/1/open as the criterion says."},` +
		`{"proof":"reads_calm","judgment":"unclear","reason":"No card names the sizes page."},` +
		`{"proof":"holdout-1","judgment":"can_pass","reason":"The foundation card adds the keys package."}]}`)
	r.pass()
	want := []string{"key_log can_pass  ", "size_bound can_pass  ", "door cannot_pass broken_test unrunnable", "reads_calm unclear  "}
	if got := r.judgedOf(t); !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	asked := r.gateway.asked()
	if len(asked) != 1 {
		t.Fatalf("%d model calls, want one", len(asked))
	}
	for _, w := range []string{"Lay out internal/server.New", `"outline":["the outline of the plan"]`, `"code":"package door"`, `"output":"Failed\nwant 400, got 404"`,
		`"result_means":"the test failed"`, `"id":"holdout-1"`, `"result_means":"the report holds no test of that name, as when the package does not build"`} {
		if !strings.Contains(asked[0], w) {
			t.Errorf("the judgment's input lacks %s: %s", w, asked[0])
		}
	}
	events := r.judgedEvents(t)
	if len(events) != 1 {
		t.Fatalf("proofs_judged = %+v, want one", events)
	}
	if got, want := detailJSON(events[0]), `{"climbs":[],"judged":[{"blocker":"","judgment":"can_pass","proof":"holdout-1"},{"blocker":"","judgment":"can_pass","proof":"size_bound"},`+
		`{"blocker":"broken_test","judgment":"cannot_pass","proof":"door"},{"blocker":"","judgment":"unclear","proof":"reads_calm"}],"revision":1}`; got != want {
		t.Fatalf("proofs_judged = %s, want %s", got, want)
	}
	if p := r.planTask(t); p.Status != "done" {
		t.Fatalf("the plan is %s, want done: nothing goes back to the planner", p.Status)
	}
	r.pass()
	if n := len(r.gateway.asked()); n != 1 || len(r.judgedEvents(t)) != 1 {
		t.Fatalf("after a second pass: %d calls, %d events; want one each", n, len(r.judgedEvents(t)))
	}
}

func TestTheJudgmentOpensOneCaseForEveryProofThePlanCannotMeet(t *testing.T) {
	pin := holdout(1, "no_go_pin", "No Go file holds a Go version")
	pin.Result, pin.Output = "failed", "8 files match: go.mod, Dockerfile, ..."
	log := holdout(2, "key_log", "Every key turn lands in the log")
	log.Result, log.Output = "missing", "undefined: keys.Log"
	r := judgedRig(t, "done", nil, pin, log)
	r.gateway.answer(`{"proofs":[` +
		`{"proof":"holdout-1","judgment":"cannot_pass","blocker":"outside_the_plan","reason":"At main 8 files hold a Go version, and no card of the plan changes them.",` +
		`"recommendation":"Add a card that moves the 8 files to the pin."},` +
		`{"proof":"holdout-2","judgment":"cannot_pass","blocker":"contradicts_the_plan","reason":"The log card writes no row for a key turn.",` +
		`"recommendation":"Make the log card write a row for every key turn."}]}`)
	r.pass()
	events := r.judgedEvents(t)
	if len(events) != 1 || !strings.HasPrefix(detailJSON(events[0]), `{"climbs":["holdout-1","holdout-2"]`) {
		t.Fatalf("proofs_judged = %+v, want one that climbs both", events)
	}
	cases := r.flagCases(t, "proof_cannot_pass")
	if len(cases) != 1 || cases[0].StateKey != "proof_cannot_pass|holdout-1 holdout-2" {
		t.Fatalf("cases = %+v, want one case keyed by both proofs", cases)
	}
	wantLines := []string{
		"The extra promise: \u201cNo Go file holds a Go version\u201d. \u201cNo Go file holds a Go version\u201d: It failed at main, as a proof must before the work. " +
			"The review model judged that the plan's cards cannot make it pass: it needs a change in code that no card of the plan changes. " +
			"The review model found: At main 8 files hold a Go version, and no card of the plan changes them. " +
			"It recommends: Add a card that moves the 8 files to the pin.",
		"The extra promise: \u201cEvery key turn lands in the log\u201d. \u201cEvery key turn lands in the log\u201d: At main its run found no test of its name, as when the test does not build. " +
			"The review model judged that the plan's cards cannot make it pass: a card of the plan makes its claim false. " +
			"The review model found: The log card writes no row for a key turn. " +
			"It recommends: Make the log card write a row for every key turn.",
	}
	facts := cases[0].Facts
	if got := strs(facts["lines"]); !slices.Equal(got, wantLines) {
		t.Errorf("lines =\n%q\nwant\n%q", got, wantLines)
	}
	if got, _ := json.Marshal(facts["holdouts"]); string(got) != "[1,2]" {
		t.Errorf("holdouts = %s, want [1,2]", got)
	}
	account, _ := facts["judgment"].(string)
	for _, w := range []string{"8 files match: go.mod, Dockerfile, ...", "undefined: keys.Log",
		"It recommends: Add a card that moves the 8 files to the pin.", "It recommends: Make the log card write a row for every key turn."} {
		if !strings.Contains(account, w) {
			t.Errorf("the case's account lacks %q:\n%s", w, account)
		}
	}
}

func strs(v any) []string {
	var out []string
	b, _ := json.Marshal(v)
	_ = json.Unmarshal(b, &out)
	return out
}

func TestTheJudgmentSendsACriterionTheCardsCannotMeetToThePlanner(t *testing.T) {
	r := judgedRig(t, "done", []factoryd.PlanProof{stored("size_bound", "failed", redMessage)})
	r.reopens()
	r.gateway.answer(sizeCannotPass)
	r.pass()
	finding := "After the prover's tests ran at main, the review model judged them against this plan's cards. The cards cannot meet these criteria:\n" +
		"- size_bound (contradicts_the_plan): The sizes card stores every size, also one over the bound. It recommends: Make the sizes card refuse a size over the bound.\n" +
		"Change the cards so that they meet each criterion, or change the criterion."
	steps := r.steps(t, "replan")
	if len(steps) != 1 || steps[0]["comment"] != finding || steps[0]["by"] != factoryd.FactoryDecider {
		t.Fatalf("the plan's replan steps %+v, want the one with the finding %q", steps, finding)
	}
	if p := r.planTask(t); p.Status != "queued" {
		t.Fatalf("the plan is %s, want queued for its planner", p.Status)
	}
	events := r.judgedEvents(t)
	if len(events) != 1 {
		t.Fatalf("proofs_judged = %+v, want one", events)
	}
	if got, want := detailJSON(events[0]), `{"climbs":[],"judged":[{"blocker":"contradicts_the_plan","judgment":"cannot_pass","proof":"size_bound"}],"replanned":true,"revision":1}`; got != want {
		t.Fatalf("proofs_judged = %s, want %s", got, want)
	}
}

const sizeCannotPass = `{"proofs":[{"proof":"size_bound","judgment":"cannot_pass","blocker":"contradicts_the_plan",` +
	`"reason":"The sizes card stores every size, also one over the bound","recommendation":"Make the sizes card refuse a size over the bound."}]}`

func TestASecondRoundJudgesAgainAndAsksNoSecondPlannerRound(t *testing.T) {
	ctx := context.Background()
	r := judgedRig(t, "done", []factoryd.PlanProof{stored("size_bound", "failed", redMessage)})
	r.reopens()
	r.gateway.answer(sizeCannotPass, sizeCannotPass)
	r.pass()
	if got := r.steps(t, "replan"); len(got) != 1 {
		t.Fatalf("after the first round: replan steps %+v, want one", got)
	}
	// the planner's revision, and the prover's second round at main
	id := planOf(r)
	if _, err := r.pg.AddPlanRevision(ctx, id, mustMarshal(judgedPlan()), "sha-2"); err != nil {
		t.Fatal(err)
	}
	second := stored("size_bound", "failed", redMessage)
	second.Round = 2
	if err := r.pg.FilePlanProofs(ctx, id, []factoryd.PlanProof{second}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.StorePlanProofs(ctx, id); err != nil {
		t.Fatal(err)
	}
	rows, err := r.pg.PlanProofs(ctx, id)
	if err != nil || len(rows) != 1 || rows[0].Judgment != "" {
		t.Fatalf("rows after the second filing = %+v, %v; want the row unjudged: its run at main is another", rows, err)
	}
	r.pass()
	if n := len(r.gateway.asked()); n != 2 {
		t.Fatalf("calls = %d (%v), want two: the second round judges the row again", n, r.gateway.tasks)
	}
	if got := r.steps(t, "replan"); len(got) != 1 {
		t.Fatalf("the plan's replan steps %+v, want the one round of the first judgment", got)
	}
	events := r.judgedEvents(t)
	if len(events) != 2 {
		t.Fatalf("proofs_judged = %+v, want one for each round", events)
	}
	want := `{"climbs":["size_bound"],"judged":[{"blocker":"contradicts_the_plan","judgment":"cannot_pass","proof":"size_bound"}],"replan_spent":true,"revision":2}`
	if got := detailJSON(events[1]); got != want {
		t.Fatalf("the second proofs_judged = %s, want %s", got, want)
	}
}

func TestTheJudgmentClimbsACriterionWhenThePlanTakesNoReplan(t *testing.T) {
	r := judgedRig(t, "closed", []factoryd.PlanProof{stored("size_bound", "failed", redMessage)})
	r.gateway.answer(`{"proofs":[{"proof":"size_bound","judgment":"cannot_pass","blocker":"outside_the_plan",` +
		`"reason":"No card changes the store.","recommendation":"Add a card that changes the store."}]}`)
	r.pass()
	events := r.judgedEvents(t)
	if len(events) != 1 {
		t.Fatalf("proofs_judged = %+v, want one", events)
	}
	want := `{"climbs":["size_bound"],"judged":[{"blocker":"outside_the_plan","judgment":"cannot_pass","proof":"size_bound"}],` +
		`"replan_refused":"Plan #` + itoa(r.planTask(t).IssueNumber) + ` is closed: a person closed it. File a new card or plan for the change.","revision":1}`
	if got := detailJSON(events[0]); got != want {
		t.Fatalf("proofs_judged = %s, want %s", got, want)
	}
}

func TestTheJudgmentAsksAboutTheUnjudgedRowsAlone(t *testing.T) {
	done := stored("size_bound", "failed", redMessage)
	r := judgedRig(t, "done", []factoryd.PlanProof{done, stored("door", "failed", redMessage)})
	r.judgeRows(t, factoryd.PlanProof{ID: "size_bound", Judgment: factoryd.JudgmentCanPass, JudgmentReason: "The sizes card adds the bound."})
	r.gateway.answer(`{"proofs":[{"proof":"door","judgment":"unclear","reason":"No card names the door."}]}`)
	r.pass()
	asked := r.gateway.asked()
	if len(asked) != 1 || !strings.Contains(asked[0], `"id":"door"`) || strings.Contains(asked[0], `"id":"size_bound"`) {
		t.Fatalf("calls = %q, want one that asks about door alone", asked)
	}
	if got, want := r.judgedOf(t), []string{"size_bound can_pass  ", "door unclear  "}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	if n := len(r.judgedEvents(t)); n != 1 {
		t.Fatalf("proofs_judged events = %d, want one", n)
	}
}

// A proofs_judged event of before the event carried its revision settles no revision: the
// pass judges the plan's rows and records its own event beside it.
func TestAJudgmentEventWithoutARevisionSettlesNothing(t *testing.T) {
	r := judgedRig(t, "done", []factoryd.PlanProof{stored("size_bound", "failed", redMessage)})
	if _, err := r.pg.Record(context.Background(), kernel.Event{TaskID: planOf(r), Repository: r.repo, Kind: factoryd.EventProofsJudged, Detail: map[string]any{"judged": []any{}}}); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(`{"proofs":[{"proof":"size_bound","judgment":"can_pass","reason":"The sizes card adds the bound."}]}`)
	r.pass()
	events := r.judgedEvents(t)
	if len(events) != 2 || !strings.Contains(detailJSON(events[len(events)-1]), `"revision":1`) {
		t.Fatalf("proofs_judged = %+v, want the old event and one of revision 1", events)
	}
}

func TestAProofFiledAfterTheJudgmentIsJudgedAndSettlesNothingTwice(t *testing.T) {
	ctx := context.Background()
	r := judgedRig(t, "done", []factoryd.PlanProof{stored("size_bound", "failed", redMessage)})
	r.gateway.answer(`{"proofs":[{"proof":"size_bound","judgment":"can_pass","reason":"The sizes card adds the bound."}]}`,
		`{"proofs":[{"proof":"door","judgment":"unclear","reason":"No card names the door."}]}`)
	r.pass()
	if err := r.pg.FilePlanProofs(ctx, planOf(r), []factoryd.PlanProof{stored("door", "failed", redMessage)}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.StorePlanProofs(ctx, planOf(r)); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if got, want := r.judgedOf(t), []string{"size_bound can_pass  ", "door unclear  "}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	if n := len(r.judgedEvents(t)); n != 1 {
		t.Fatalf("proofs_judged events = %d, want one: the revision was settled", n)
	}
}

func TestTheJudgmentLeavesTheRowsWhenTheCallFails(t *testing.T) {
	r := judgedRig(t, "done", []factoryd.PlanProof{stored("size_bound", "failed", redMessage)})
	r.pass()
	if got, want := r.judgedOf(t), []string{"size_bound   "}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	if n := len(r.judgedEvents(t)); n != 0 {
		t.Fatalf("proofs_judged events = %d, want none", n)
	}
	if step := r.steps(t, "proofs_not_judged"); len(step) != 1 {
		t.Fatalf("the plan's timeline holds %d proofs_not_judged lines, want one", len(step))
	}
}

func TestTheJudgmentRefusesAnAnswerWithFaults(t *testing.T) {
	r := judgedRig(t, "done", []factoryd.PlanProof{stored("size_bound", "failed", redMessage), stored("door", "failed", redMessage)})
	r.gateway.answer(`{"proofs":[` +
		`{"proof":"size_bound","judgment":"can_pass","blocker":"outside_the_plan","reason":"r"},` +
		`{"proof":"nope","judgment":"cannot_pass","blocker":"broken_test","reason":"r"},` +
		`{"proof":"size_bound","judgment":"unclear","reason":"r","recommendation":"x"}]}`)
	r.pass()
	if got, want := r.judgedOf(t), []string{"size_bound   ", "door   "}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q: an answer with faults judges nothing", got, want)
	}
	if n := len(r.judgedEvents(t)); n != 0 {
		t.Fatalf("proofs_judged events = %d, want none", n)
	}
}

func TestTheJudgmentInputCarriesTheCardsAndEachProofsRun(t *testing.T) {
	r := judgedRig(t, "done", []factoryd.PlanProof{stored("size_bound", "not run", "the runner pod ran no test")})
	r.gateway.answer(`{"proofs":[{"proof":"size_bound","judgment":"unclear","reason":"r"}]}`)
	r.pass()
	asked := r.gateway.asked()
	if len(asked) != 1 {
		t.Fatalf("%d calls, want one", len(asked))
	}
	for _, w := range []string{`"outline":["the outline of the plan"]`, `"key":"base"`, `"key":"integ"`,
		`"result":"not run","result_means":"the factory could not start the run, so no test ran","output":"the runner pod ran no test"`} {
		if !strings.Contains(asked[0], w) {
			t.Errorf("the input lacks %s: %s", w, asked[0])
		}
	}
}

func TestTheProjectAgentDropsAPromiseThePlanCannotMeet(t *testing.T) {
	ctx := context.Background()
	cannot := func(t *testing.T, level string) (*rig, int64) {
		t.Helper()
		hold := holdout(1, "no_go_pin", "No Go file holds a Go version")
		hold.Result, hold.Output = "failed", "8 files match: go.mod, Dockerfile, ..."
		r := judgedRig(t, "done", nil, hold)
		r.gateway.answer(`{"proofs":[{"proof":"holdout-1","judgment":"cannot_pass","blocker":"outside_the_plan","reason":"At main 8 files hold a Go version, and no card of the plan changes them.",` +
			`"recommendation":"Add a card that moves the 8 files to the pin."}]}`)
		r.pass()
		r.atLevel(t, level)
		cases := r.flagCases(t, "proof_cannot_pass")
		if len(cases) != 1 {
			t.Fatalf("cases = %+v, want one", cases)
		}
		return r, cases[0].ID
	}
	press := func(r *rig, id int64) (factoryd.ActResult, error) {
		return r.runner.Act(ctx, factoryd.ActInput{TaskID: planOf(r), CaseID: id, By: factoryd.ChatUser, Via: factoryd.ViaChat, Rung: 2, Res: factoryd.Resolution{Action: factoryd.ActDropPromise}})
	}
	r, id := cannot(t, policy.AutonomyFullAuto)
	got, err := press(r, id)
	if err != nil {
		t.Fatalf("Act: %v", err)
	}
	if got.Case.Status != factoryd.CaseResolved || got.Proposed {
		t.Fatalf("case %s, proposed %v; want the case resolved by the project agent", got.Case.Status, got.Proposed)
	}
	rows, err := r.pg.PlanProofs(ctx, planOf(r))
	if err != nil || len(rows) != 1 || rows[0].State != factoryd.ProofDropped {
		t.Fatalf("rows = %+v, %v; want the hold-out dropped", rows, err)
	}
	decided, err := r.pg.TaskEventsOfKind(ctx, planOf(r), factoryd.EventHoldoutDecided, 10)
	if err != nil || len(decided) != 1 || decided[0].Detail["verb"] != "drop" || decided[0].Detail["by"] != factoryd.ChatUser ||
		decided[0].Detail["reason"] != "the review model judged that the plan's cards cannot make its test pass" {
		t.Fatalf("holdout_decided = %+v, %v; want one drop by the project agent", decided, err)
	}
	if want := "Took 1 extra promise off plan #" + itoa(r.planTask(t).IssueNumber); !strings.Contains(got.Text, want) {
		t.Errorf("the answer reads %q, want %q", got.Text, want)
	}

	below, belowID := cannot(t, policy.AutonomyAssisted)
	_, err = press(below, belowID)
	if err == nil || !strings.Contains(err.Error(), "hand_up") || !strings.Contains(err.Error(), factoryd.ActDropPromise) {
		t.Fatalf("below full auto: %v; want a refusal that names the hand up with drop_promise", err)
	}
	if rows, _ := below.pg.PlanProofs(ctx, planOf(below)); rows[0].State != factoryd.ProofOkayed && rows[0].State != factoryd.ProofStored {
		t.Fatalf("below full auto the promise is %s, want it kept", rows[0].State)
	}

	off, offID := cannot(t, policy.AutonomyFullAuto)
	if did, err := off.pg.DropPlanProof(ctx, planOf(off), 1); err != nil || !did {
		t.Fatalf("a human's drop: %v, %v", did, err)
	}
	got, err = press(off, offID)
	if err != nil || !strings.Contains(got.Text, "off the plan already") {
		t.Fatalf("a press on a promise dropped already: %q, %v", got.Text, err)
	}
	if decided, _ := off.pg.TaskEventsOfKind(ctx, planOf(off), factoryd.EventHoldoutDecided, 10); len(decided) != 0 {
		t.Fatalf("holdout_decided = %+v, want none from the press", decided)
	}
}

func TestDropPromiseIsOfferedOnTheJudgmentsAskAlone(t *testing.T) {
	drop, ok := factoryd.ActionByName(factoryd.ActDropPromise)
	if !ok {
		t.Fatal("the action table holds no drop_promise")
	}
	for _, tc := range []struct {
		name   string
		facts  factoryd.CaseFacts
		refuse string
	}{
		{"the judgment's ask with an extra promise", factoryd.CaseFacts{Kind: factoryd.CaseMonitorFlag, Flag: "proof_cannot_pass", Holdouts: []int{4}}, ""},
		{"the judgment's ask with none", factoryd.CaseFacts{Kind: factoryd.CaseMonitorFlag, Flag: "proof_cannot_pass"}, "names no extra promise"},
		{"another flag", factoryd.CaseFacts{Kind: factoryd.CaseMonitorFlag, Flag: "proofs_missing", Holdouts: []int{4}}, "is no such ask"},
	} {
		why := drop.Applies(tc.facts, factoryd.Resolution{Action: factoryd.ActDropPromise})
		if tc.refuse == "" && why != "" || tc.refuse != "" && !strings.Contains(why, tc.refuse) {
			t.Errorf("%s: %q, want %q", tc.name, why, tc.refuse)
		}
	}
}

func TestAProofCannotPassFlagOnADonePlanOnlyThere(t *testing.T) {
	for status, opens := range map[string]bool{"done": true, "failed": false, "closed": false} {
		t.Run(status, func(t *testing.T) {
			hold := holdout(1, "no_go_pin", "No Go file holds a Go version")
			hold.Result, hold.Output = "failed", "8 files match"
			r := judgedRig(t, status, nil, hold)
			r.gateway.answer(`{"proofs":[{"proof":"holdout-1","judgment":"cannot_pass","blocker":"outside_the_plan","reason":"No card changes the 8 files.","recommendation":"Move them."}]}`)
			r.pass()
			if got := len(r.flagCases(t, "proof_cannot_pass")); (got == 1) != opens {
				t.Fatalf("on a %s plan: %d cases, want opens %t", status, got, opens)
			}
		})
	}
}

func TestTheJudgmentOfAProofIsAsAHumanReadsIt(t *testing.T) {
	for _, tc := range []struct {
		pp   factoryd.PlanProof
		want string
	}{
		{factoryd.PlanProof{}, ""},
		{factoryd.PlanProof{Judgment: factoryd.JudgmentCanPass, JudgmentReason: "r."}, "The review model judged that the plan's cards can make it pass."},
		{factoryd.PlanProof{Judgment: factoryd.JudgmentUnclear}, "The review model could not judge whether the plan's cards can make it pass."},
		{factoryd.PlanProof{Judgment: factoryd.JudgmentCannotPass, Blocker: factoryd.BlockerContradicts, JudgmentReason: "The sizes card stores every size"},
			"The review model judged that the plan's cards cannot make it pass: a card of the plan makes its claim false. The sizes card stores every size."},
	} {
		if got := tc.pp.JudgedLine(); got != tc.want {
			t.Errorf("JudgedLine(%+v) = %q, want %q", tc.pp, got, tc.want)
		}
	}
}
