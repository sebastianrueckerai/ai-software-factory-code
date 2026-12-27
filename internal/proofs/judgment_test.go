package proofs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

func TestTheJudgmentStoresEachJudgment(t *testing.T) {
	hold := holdout(1, "key_log", "Every key turn lands in the log")
	hold.Result, hold.Output = "missing", "undefined: keys.Log"
	r := judgedRig(t, "done", []gateresults.PlanProof{stored("size_bound", "failed", redMessage), stored("door", "failed", redMessage), stored("reads_calm", "passed", "ok")}, hold)
	r.gateway.answer(`{"proofs":[` +
		`{"proof":"size_bound","judgment":"can_pass","reason":"The sizes card adds the bound to POST /api/sizes."},` +
		`{"proof":"door","judgment":"cannot_pass","blocker":"broken_test","reason":"The test posts to /door, a path no card serves.","recommendation":"Post to /doors/1/open as the criterion says."},` +
		`{"proof":"reads_calm","judgment":"unclear","reason":"No card names the sizes page.","asserts":"claim"},` +
		`{"proof":"holdout-1","judgment":"can_pass","reason":"The foundation card adds the keys package."}]}`)
	r.pass()
	want := []string{"key_log can_pass ", "size_bound can_pass ", "door cannot_pass broken_test", "reads_calm unclear "}
	if got := r.judgedOf(t); !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	asked := r.gateway.asked()
	if len(asked) != 1 {
		t.Fatalf("%d model calls, want one", len(asked))
	}
	for _, w := range []string{"Lay out internal/server.New", `"stages":[{"id":"doors","title":"Doors that open","summary":"A door opens for its key."}]`, `"code":"package door"`, `"output":"Failed\nwant 400, got 404"`,
		`"result_means":"failed at main: the code on main does not yet do what the test asserts"`, `"id":"holdout-1"`,
		`"result_means":"did not build or ran no test of its name at main: main lacks code the test calls, as when a later card of its stage adds it, or the test is broken"`} {
		if !strings.Contains(asked[0], w) {
			t.Errorf("the judgment's input lacks %s: %s", w, asked[0])
		}
	}
	if strings.Contains(asked[0], "Each turn of a key is logged.") {
		t.Errorf("the judgment's input holds stage logs, which is ahead: %s", asked[0])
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

// The judgment's input tells the three results at main apart: a test that
// fails there, one that passes there and one that does not build there
// each carry their result and a meaning of their own.
func TestTheJudgmentsInputTellsEachResultAtMainApart(t *testing.T) {
	failed, passed, missing := stored("size_bound", "failed", redMessage), stored("door", "passed", ""), holdout(3, "key_log", "Every key turn lands in the log")
	missing.Result, missing.Output = "missing", "undefined: keys.Log"
	b, err := json.Marshal(factoryd.JudgmentInput(judgedPlan(), []gateresults.PlanProof{failed, passed, missing}))
	if err != nil {
		t.Fatal(err)
	}
	var in struct {
		Proofs []struct {
			ID          string `json:"id"`
			Result      string `json:"result"`
			ResultMeans string `json:"result_means"`
		} `json:"proofs"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		t.Fatal(err)
	}
	var got []string
	means := map[string]bool{}
	for _, p := range in.Proofs {
		got = append(got, p.ID+" "+p.Result)
		means[p.ResultMeans] = true
	}
	if want := []string{"size_bound failed", "door passed", "holdout-3 missing"}; !slices.Equal(got, want) {
		t.Errorf("the input's proofs = %q, want %q", got, want)
	}
	if len(means) != 3 || means[""] {
		t.Errorf("the input's meanings = %v, want three, none empty: %s", means, b)
	}
}

// A test that passed at main asks the judgment what it asserts: an answer
// without it is refused, and one that gives it to a test that did not
// pass is refused too.
func TestTheJudgmentOfATestThatPassedAtMainSaysWhatItAsserts(t *testing.T) {
	in := factoryd.JudgmentInput(judgedPlan(), []gateresults.PlanProof{stored("door", "passed", ""), stored("size_bound", "failed", redMessage)})
	answer := func(door, size string) factoryd.ProofJudgmentAnswer {
		var a factoryd.ProofJudgmentAnswer
		raw := `{"proofs":[{"proof":"door","judgment":"can_pass","reason":"r"` + door + `},{"proof":"size_bound","judgment":"can_pass","reason":"r"` + size + `}]}`
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	for _, tc := range []struct {
		door, size string
		want       []string
	}{
		{"", "", []string{"proofs[0].asserts: set with a proof whose result is passed and that names no artifact alone"}},
		{`,"asserts":"nothing"`, `,"asserts":"claim"`, []string{"proofs[1].asserts: set with a proof whose result is passed and that names no artifact alone"}},
		{`,"asserts":"claim"`, "", nil},
	} {
		var got []string
		for _, f := range answer(tc.door, tc.size).Faults(in) {
			got = append(got, f.Line)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("asserts %q, %q: faults %q, want %q", tc.door, tc.size, got, tc.want)
		}
	}
}

// A row judged before the judgment asked what a test that passed at main
// asserts, as plan t-f9976ced3ded's holdout-1 (passed at main, judged
// can_pass), is unjudged by that question alone: the pass judges it again
// and stores the answer.
func TestARowJudgedBeforeTheQuestionOfWhatItAssertsIsJudgedAgain(t *testing.T) {
	ctx := context.Background()
	old := holdout(1, "parse_empty_text", "Empty board text is refused")
	old.Result = "passed"
	missing := holdout(2, "key_log", "Every key turn lands in the log")
	missing.Result = "missing"
	r := judgedRig(t, "running", nil, old, missing)
	if err := r.pg.JudgePlanProofs(ctx, r.plan(), []gateresults.PlanProof{{Idx: 1, Judgment: "can_pass", JudgmentReason: "the parser card built it"},
		{Idx: 2, Judgment: "can_pass", JudgmentReason: "the log card adds it"}}); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(`{"proofs":[{"proof":"holdout-1","judgment":"can_pass","reason":"It fails when Parse accepts empty text.","asserts":"claim"}]}`)
	r.pass()
	asked := r.gateway.asked()
	if len(asked) != 1 || !strings.Contains(asked[0], `"id":"holdout-1"`) || strings.Contains(asked[0], `"id":"holdout-2"`) {
		t.Fatalf("model calls = %q, want one that judges holdout-1 alone", asked)
	}
	rows, err := r.pg.PlanProofs(ctx, r.plan())
	if err != nil || len(rows) != 2 || rows[0].Asserts != gateresults.AssertsClaim || rows[0].JudgmentReason != "It fails when Parse accepts empty text." {
		t.Fatalf("rows = %+v, %v; want holdout-1 judged again, asserting its claim", rows, err)
	}
	r.pass()
	if n := len(r.gateway.asked()); n != 1 {
		t.Errorf("model calls after a second pass = %d, want one", n)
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
		"The extra promise: \u201cNo Go file holds a Go version\u201d. \u201cNo Go file holds a Go version\u201d: It failed at main: the code on main does not yet do what the test asserts. " +
			"The review model judged that the plan's cards cannot make it pass, because it needs a change in code that no card of the plan changes. " +
			"The review model found: At main 8 files hold a Go version, and no card of the plan changes them. " +
			"It recommends: Add a card that moves the 8 files to the pin.",
		"The extra promise: \u201cEvery key turn lands in the log\u201d. \u201cEvery key turn lands in the log\u201d: It did not build or ran no test of its name at main: main lacks code the test calls, as when a later card of its stage adds it, or the test is broken. " +
			"The review model judged that the plan's cards cannot make it pass, because a card of the plan makes its claim false. " +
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
	for _, w := range []string{"The extra promise holdout 1: \u201cNo Go file holds a Go version\u201d.", "The extra promise holdout 2: \u201cEvery key turn lands in the log\u201d.",
		"8 files match: go.mod, Dockerfile, ...", "undefined: keys.Log",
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

// The drop on a proof_cannot_pass ask takes each extra promise it names
// off the plan with the judgment's reason, but one a criteria gate of the
// plan's cards found green stays, and the result says so: holdout-1 goes,
// holdout-2, green at the sizes card's gate, stays stored.
func TestTheDropOfAnAskKeepsAnExtraPromiseAGateFoundMet(t *testing.T) {
	pin := holdout(1, "no_go_pin", "No Go file holds a Go version")
	pin.Result = "failed"
	log := holdout(2, "key_log", "Every key turn lands in the log")
	log.Result = "missing"
	r := judgedRig(t, "done", nil, pin, log)
	r.fullAuto()
	r.gateway.answer(`{"proofs":[` +
		`{"proof":"holdout-1","judgment":"cannot_pass","blocker":"outside_the_plan","reason":"No card changes the 8 files.","recommendation":"Add a card."},` +
		`{"proof":"holdout-2","judgment":"cannot_pass","blocker":"contradicts_the_plan","reason":"The log card writes no row.","recommendation":"Write a row."}]}`)
	r.pass()
	found := r.flagCases(t, "proof_cannot_pass")
	if len(found) != 1 {
		t.Fatalf("cases = %+v, want one", found)
	}
	ctx := context.Background()
	if _, err := r.pg.DB().ExecContext(ctx, `INSERT INTO events (repository, task_id, kind, actor, via, detail)
		VALUES ($1, $2, 'gate_criteria', 'factoryd', 'factoryd', '{"holdouts": [{"id": "holdout-2", "verdict": "green"}]}')`, r.repo, "c-"+r.task); err != nil {
		t.Fatal(err)
	}
	plan, _, err := r.pg.Task(ctx, r.plan())
	if err != nil {
		t.Fatal(err)
	}
	preview, err := r.runner.Act(ctx, factoryd.ActInput{TaskID: r.plan(), CaseID: found[0].ID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2, Hold: true,
		Res: cases.Resolution{Action: cases.ActDropPromise, Args: map[string]any{"holdouts": []any{1.0, 2.0}}}})
	ahead := fmt.Sprintf(" does this: It takes 1 extra promise off plan #%d: holdout 1 \"No Go file holds a Go version\". No test of it runs at the gate. "+
		"A criteria gate found holdout 2 \"Every key turn lands in the log\" met already, so the plan keeps it. It cannot be undone.", plan.IssueNumber)
	if err != nil || !preview.Held || !strings.Contains(preview.Text, ahead) {
		t.Fatalf("the preview = %+v, %v; want it held with %q", preview, err, ahead)
	}
	press, err := humanDrop(cases.FactsOf(found[0]))
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.runner.Act(ctx, factoryd.ActInput{TaskID: r.plan(), CaseID: found[0].ID, By: "sebastian", Rung: 3, Res: press})
	want := fmt.Sprintf("Took 1 extra promise off plan #%d: holdout 1 \"No Go file holds a Go version\". No test of it runs at the gate. "+
		"A criteria gate found holdout 2 \"Every key turn lands in the log\" met already, so the plan keeps it.", plan.IssueNumber)
	if err != nil || len(res.Did) != 1 || res.Did[0].Result != want {
		t.Fatalf("the drop = %+v, %v; want %q", res.Did, err, want)
	}
	rows, err := r.pg.PlanProofs(ctx, r.plan())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, pp := range rows {
		got = append(got, pp.ID+" "+pp.State+" "+pp.DropReason)
	}
	if w := []string{"no_go_pin dropped the review model judged that the plan's cards cannot make its test pass", "key_log stored "}; !slices.Equal(got, w) {
		t.Fatalf("rows %q, want %q", got, w)
	}
}

// The integration card whose gate opened an extra promise's test, which
// its sessions could not make pass, asks a human: the ask, whose trip
// recorded the promise, offers its drop, and the drop takes it off the plan and resolves the ask
// with no note of its own: the card's next session reads the drop from the
// plan's rows, as after a human's drop on the plan's card.
func TestTheAskOfACardWhoseGateOpenedAPromiseDropsItAndItsTest(t *testing.T) {
	log := holdout(1, "key_log", "Every key turn lands in the log")
	log.Result = "failed"
	r := judgedRig(t, "done", nil, log)
	r.cfg.Workflows = liveWorkflows{}
	r.build()
	ctx := context.Background()
	if _, err := r.pg.OpenPlanProof(ctx, r.plan(), 1); err != nil {
		t.Fatal(err)
	}
	card := "i-" + r.task
	r.cardOf(card, "integ", "waiting-human")
	c, _, err := r.pg.OpenCase(ctx, cases.Case{TaskID: card, Repository: r.repo, Kind: casekinds.CaseCheckinHuman, StateKey: "goal",
		Problem: "check-in: goal_conflict: 1 repo test still red on a route this card may not build", Facts: map[string]any{"reason_kind": "goal_conflict", "open_holdouts": []int{1}}})
	if err != nil {
		t.Fatal(err)
	}
	task, _, err := r.pg.Task(ctx, card)
	if err != nil {
		t.Fatal(err)
	}
	f, err := r.runner.FactsAtCase(ctx, task, c)
	if err != nil {
		t.Fatal(err)
	}
	press, err := humanDrop(f)
	drop, _ := cases.ActionByName(cases.ActDropPromise)
	if err != nil || !slices.Equal(f.Holdouts, []int{1}) || drop.Refusal(f, 3, press) != "" {
		t.Fatalf("holdouts %v, the press %v, the drop refused: %q; want [1] and the drop offered", f.Holdouts, err, drop.Refusal(f, 3, press))
	}
	face := factoryd.FaceOf(c, cases.Facts{CaseFacts: f})
	if !slices.ContainsFunc(slices.Concat(face.Answers, face.More), func(a cases.Answer) bool { return a.Label == "Drop what cannot pass" }) {
		t.Fatalf("the face offers %+v, want Drop what cannot pass among them", slices.Concat(face.Answers, face.More))
	}
	if statement, err := r.runner.RungTwoStatement(ctx, c.ID, r.pg); err != nil || !strings.Contains(statement,
		"The ask's extra promises, which `drop_promise` drops for good by the numbers its `holdouts` lists:\n"+
			"- holdout 1: Every key turn lands in the log\n  inputs: three turns of key 7\n  expected: three log rows\n") {
		t.Fatalf("the statement = %q, %v; want it to list holdout 1 with its facts", statement, err)
	}
	plan := r.planTask(t)
	_, err = r.runner.Act(ctx, factoryd.ActInput{TaskID: card, CaseID: c.ID, By: "sebastian", Rung: 3, Res: cases.Resolution{Action: cases.ActDropPromise}})
	if want := "this answer lists no extra promise in `holdouts`: list those to drop among holdout 1; " +
		"`continue` keeps them, and the card goes on with your note; `replan` keeps them and has the planner change the cards, and the human may take "; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("a drop that names none = %v, want the refusal %q", err, want)
	}
	res, err := r.runner.Act(ctx, factoryd.ActInput{TaskID: card, CaseID: c.ID, By: "sebastian", Rung: 3, Res: press})
	want := fmt.Sprintf("Took 1 extra promise off plan #%d: holdout 1 \"Every key turn lands in the log\". No test of it runs at the gate. The card's next session deletes its test from its branch.", plan.IssueNumber)
	if err != nil || len(res.Did) != 1 || res.Did[0].Result != want {
		t.Fatalf("the drop = %+v, %v; want %q", res.Did, err, want)
	}
	rows, err := r.pg.PlanProofs(ctx, r.plan())
	if err != nil || len(rows) != 1 || rows[0].State != gateresults.ProofDropped || rows[0].DropReason != "the stage's cards could not make its opened test pass" {
		t.Fatalf("rows %+v, %v; want key_log dropped for its opened test", rows, err)
	}
	ended, err := r.pg.CaseByID(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ended.Resolution == nil || ended.Resolution.Action != cases.ActDropPromise || ended.Resolution.Reason != "" {
		t.Fatalf("the resolution %+v, want drop_promise with no note", ended.Resolution)
	}
}

// humanDrop is the resolution of a human's one press of Drop what cannot
// pass on facts f: its fields stay unseen, and the press names every
// extra promise of the ask.
func humanDrop(f cases.CaseFacts) (cases.Resolution, error) {
	drop, _ := cases.AnswerOf(cases.ActDropPromise)
	return drop.Press(cases.Facts{CaseFacts: f}, nil, "")
}

// The project agent's drop on a proof_cannot_pass ask names by number the
// extra promises it takes off the plan, which its statement's account
// names once each: an answer that names none, a number the ask does not
// hold, or no list of integers, is refused with the ask's numbers and
// drops nothing; one that names holdout 2 drops nothing until its call
// with confirm, and first says in the drop's own words what it takes off;
// then it drops holdout 2 alone, and the result says that holdout 1 and
// holdout 3 stay.
func TestTheAgentsDropNamesTheExtraPromisesItTakesOff(t *testing.T) {
	r, found := cannotPassAsk(t)
	ctx := context.Background()
	statement, err := r.runner.RungTwoStatement(ctx, found[0].ID, r.pg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"The extra promise holdout 1: \u201cNo Go file holds a Go version\u201d.",
		"The extra promise holdout 2: \u201cEvery key turn lands in the log\u201d.", "The extra promise holdout 3: \u201cA door opens for its key\u201d."} {
		if strings.Count(statement, want) != 1 {
			t.Errorf("the statement holds %q %d times, want once:\n%s", want, strings.Count(statement, want), statement)
		}
	}
	if strings.Contains(statement, "The ask's extra promises") {
		t.Errorf("the statement lists the extra promises beside its account:\n%s", statement)
	}
	confirm := false
	drop := func(args string) (factoryd.ActResult, error) {
		var res cases.Resolution
		if err := json.Unmarshal([]byte(`{"action":"drop_promise","args":`+args+`}`), &res); err != nil {
			t.Fatal(err)
		}
		return r.runner.Act(ctx, factoryd.ActInput{TaskID: r.plan(), CaseID: found[0].ID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2, Hold: !confirm, Res: res})
	}
	states := func() []string {
		rows, err := r.pg.PlanProofs(ctx, r.plan())
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, pp := range rows {
			out = append(out, pp.ID+" "+pp.State)
		}
		return out
	}
	const on = "holdout 1, holdout 2 and holdout 3"
	for args, want := range map[string]string{
		`{"summary":"Placeholder","title":"Placeholder"}`: "this answer lists no extra promise in `holdouts`: list those to drop among " + on +
			"; `settle` with all of them in `holdouts` keeps them and ends the ask; `replan` keeps them and has the planner change the cards, and the factory agent may take ",
		`{"holdouts":[2,4]}`:         "this ask names no extra promise holdout 4: list in `holdouts` the numbers of those to drop among " + on + ", and the factory agent may take ",
		`{"holdouts":["holdout-2"]}`: "this answer's `holdouts` is no list of integers: list in it the numbers of those to drop among " + on + ", such as [1] for holdout 1, and the factory agent may take ",
	} {
		if _, err := drop(args); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("args %s: %v, want the refusal %q", args, err, want)
		}
	}
	if got, want := states(), []string{"no_go_pin stored", "key_log stored", "door_key stored"}; !slices.Equal(got, want) {
		t.Fatalf("after the refusals the rows are %q, want %q", got, want)
	}
	res, err := drop(`{"holdouts":[2]}`)
	held := fmt.Sprintf(" does this: It takes 1 extra promise off plan #%d: holdout 2 \"Every key turn lands in the log\". No test of it runs at the gate. "+
		"The ask ends, and holdout 1 and holdout 3 stay on the plan: the gate still runs their tests. It cannot be undone.", r.planTask(t).IssueNumber)
	if err != nil || !res.Held || !strings.Contains(res.Text, held) {
		t.Fatalf("the unconfirmed drop of holdout 2 = %+v, %v; want it held with %q", res, err, held)
	}
	if got, want := states(), []string{"no_go_pin stored", "key_log stored", "door_key stored"}; !slices.Equal(got, want) {
		t.Fatalf("after the unconfirmed drop the rows are %q, want %q", got, want)
	}
	confirm = true
	res, err = drop(`{"holdouts":[2]}`)
	want := fmt.Sprintf("Took 1 extra promise off plan #%d: holdout 2 \"Every key turn lands in the log\". No test of it runs at the gate. "+
		"The ask ends, and holdout 1 and holdout 3 stay on the plan: the gate still runs their tests.", r.planTask(t).IssueNumber)
	if args, _ := json.Marshal(res.Did); err != nil || len(res.Did) != 1 || res.Did[0].Result != want || !strings.Contains(string(args), `"args":{"holdouts":[2]}`) {
		t.Fatalf("the drop of holdout 2 = %s, %v; want %q with the args holdouts [2]", args, err, want)
	}
	if got, want := states(), []string{"no_go_pin stored", "key_log dropped", "door_key stored"}; !slices.Equal(got, want) {
		t.Fatalf("after the drop of holdout 2 the rows are %q, want %q", got, want)
	}
}

// cannotPassAsk is a plan at full auto whose judgment found its three
// extra promises unable to pass, holdout 1 to holdout 3, and the one
// proof_cannot_pass case it asks.
func cannotPassAsk(t *testing.T) (*rig, []cases.Case) {
	t.Helper()
	pin, log, door := holdout(1, "no_go_pin", "No Go file holds a Go version"), holdout(2, "key_log", "Every key turn lands in the log"), holdout(3, "door_key", "A door opens for its key")
	pin.Result, log.Result, door.Result = "failed", "failed", "failed"
	r := judgedRig(t, "done", nil, pin, log, door)
	r.fullAuto()
	r.gateway.answer(`{"proofs":[` +
		`{"proof":"holdout-1","judgment":"cannot_pass","blocker":"outside_the_plan","reason":"No card changes the 8 files.","recommendation":"Add a card."},` +
		`{"proof":"holdout-2","judgment":"cannot_pass","blocker":"contradicts_the_plan","reason":"The log card writes no row.","recommendation":"Write a row."},` +
		`{"proof":"holdout-3","judgment":"cannot_pass","blocker":"contradicts_the_plan","reason":"No card opens a door.","recommendation":"Open it."}]}`)
	r.pass()
	found := r.flagCases(t, "proof_cannot_pass")
	if len(found) != 1 {
		t.Fatalf("cases = %+v, want one", found)
	}
	return r, found
}

// The agent's drop of extra promises the plan dropped already takes
// nothing, so it asks no confirm: its first call runs, says so and ends
// the ask.
func TestADropThatTakesNothingRunsWithoutAHold(t *testing.T) {
	r, found := cannotPassAsk(t)
	ctx := context.Background()
	if did, err := r.pg.DropPlanProof(ctx, r.plan(), 2, "dropped before the answer"); err != nil || !did {
		t.Fatalf("the drop of holdout 2 before the answer = %v, %v; want it dropped", did, err)
	}
	res, err := r.runner.Act(ctx, factoryd.ActInput{TaskID: r.plan(), CaseID: found[0].ID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2, Hold: true,
		Res: cases.Resolution{Action: cases.ActDropPromise, Args: map[string]any{"holdouts": []any{2.0}}}})
	want := "Every extra promise this answer names was off the plan already. The ask ends, and holdout 1 and holdout 3 stay on the plan: the gate still runs their tests."
	if err != nil || res.Held || len(res.Did) != 1 || res.Did[0].Result != want {
		t.Fatalf("the drop of holdout 2 dropped already = %+v, %v; want it run with %q", res, err, want)
	}
}

// The judgment settles each proof once: a proof stored later in the same
// revision is judged and settled on its own, so a cannot_pass among the
// later ones reaches its writer as an earlier one does.
func TestAProofStoredLaterInARevisionIsSettledOnItsOwn(t *testing.T) {
	r := judgedRig(t, "done", []gateresults.PlanProof{stored("size_bound", "failed", redMessage), stored("door", "failed", redMessage)})
	r.gateway.answer(`{"proofs":[{"proof":"size_bound","judgment":"can_pass","reason":"The sizes card adds the bound."},` +
		`{"proof":"door","judgment":"can_pass","reason":"The doors card serves the route."}]}`)
	r.pass()
	ctx := context.Background()
	late := stored("group_open", "failed", redMessage)
	late.Idx = 9
	if err := r.pg.FilePlanProofs(ctx, r.plan(), []gateresults.PlanProof{late}); err != nil {
		t.Fatal(err)
	}
	rows, err := r.pg.PlanProofs(ctx, r.plan())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(pp gateresults.PlanProof) bool { return pp.ID == "group_open" })
	if err := r.pg.StorePlanProofs(ctx, r.plan(), []int{rows[i].Idx}); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(`{"proofs":[{"proof":"group_open","judgment":"cannot_pass","blocker":"broken_test","reason":"The test reads /group, which no card serves.","recommendation":"Read /groups/7."}]}`)
	r.pass()
	events := r.judgedEvents(t)
	if len(events) != 2 {
		t.Fatalf("proofs_judged = %d events, want the first store's and the later one's", len(events))
	}
	var got []string
	for _, e := range events {
		got = append(got, detailJSON(e))
	}
	slices.Sort(got)
	want := []string{
		`{"climbs":[],"judged":[{"blocker":"","judgment":"can_pass","proof":"size_bound"},{"blocker":"","judgment":"can_pass","proof":"door"}],"revision":1}`,
		`{"climbs":[],"judged":[{"blocker":"broken_test","judgment":"cannot_pass","proof":"group_open"}],"revision":1}`,
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("proofs_judged = %q, want %q", got, want)
	}
}

// The project agent's send-back on a proof_cannot_pass ask, which its
// statement and the human's face offer: one with no note, a number the
// ask does not hold, or a test not stored is refused and sends nothing;
// one that names holdout 2 sends its test back on its first call, which
// changes nothing for good, and the result says that holdout 1 and holdout
// 3 stay as they are.
func TestTheAgentSendsATestOfTheAskBackToItsProver(t *testing.T) {
	r, found := cannotPassAsk(t)
	ctx := context.Background()
	statement, err := r.runner.RungTwoStatement(ctx, found[0].ID, r.pg)
	offer := "\n- return_test, which sends the tests of the extra promises its `holdouts` lists back to the prover with your note, once for each test: " +
		"the prover writes it again and the review model judges it again. The tests it does not list stay.\n"
	if err != nil || !factoryd.StatementOffers(statement, cases.ActReturnTest) || !strings.Contains(statement, offer) {
		t.Fatalf("the statement = %q, %v; want it to offer return_test with %q", statement, err, offer)
	}
	for _, effect := range []string{
		"\n- settle, which keeps every test that its `holdouts` lists, ends the ask and changes no test. The list must hold every test of this ask.\n",
		"\n- drop_promise, which takes the extra promises its `holdouts` lists off the plan for good, each with its test. The tests it does not list stay.\n",
	} {
		if !strings.Contains(statement, effect) {
			t.Fatalf("the statement = %q, want the offer %q", statement, effect)
		}
	}
	face := factoryd.FaceOf(found[0], cases.Facts{CaseFacts: cases.FactsOf(found[0])})
	if !slices.ContainsFunc(slices.Concat(face.Answers, face.More), func(a cases.Answer) bool { return a.Label == "Send the tests back" }) {
		t.Fatalf("the face offers %+v, want Send the tests back among them", slices.Concat(face.Answers, face.More))
	}
	if did, err := r.pg.DropPlanProof(ctx, r.plan(), 3, "dropped before the answer"); err != nil || !did {
		t.Fatalf("the drop of holdout 3 = %v, %v; want it dropped", did, err)
	}
	send := func(args map[string]any, note string) (factoryd.ActResult, error) {
		return r.runner.Act(ctx, factoryd.ActInput{TaskID: r.plan(), CaseID: found[0].ID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2, Hold: true,
			Res: cases.Resolution{Action: cases.ActReturnTest, Args: args, Note: note}})
	}
	const note = "Check the test against main."
	for _, refused := range []struct {
		args map[string]any
		note string
		want string
	}{
		{map[string]any{"holdouts": []any{2.0}}, " ", "`return_test` needs a note in `text` that says what the prover should check in each test"},
		{map[string]any{"holdouts": []any{2.0, 4.0}}, note, "this ask names no extra promise holdout 4: list in `holdouts` the numbers of those whose tests go back among holdout 1, holdout 2 and holdout 3"},
		{map[string]any{"holdouts": []any{2.0, 3.0}}, note, "holdout 3 is off the plan already, so no test of it goes back: settle the ask"},
	} {
		if _, err := send(refused.args, refused.note); err == nil || !strings.HasPrefix(err.Error(), refused.want) {
			t.Errorf("args %v, note %q: %v; want the refusal %q", refused.args, refused.note, err, refused.want)
		}
	}
	res, err := send(map[string]any{"holdouts": []any{2.0}}, note)
	want := fmt.Sprintf("Sent 1 test of plan #%d back to the prover: holdout 2 \"Every key turn lands in the log\". It writes it again with the note, and the review model judges it again. "+
		"The ask ends, and holdout 1 stays as it is.", r.planTask(t).IssueNumber)
	if err != nil || res.Held || len(res.Did) != 1 || res.Did[0].Result != want {
		t.Fatalf("the send-back of holdout 2 = %+v, %v; want it run on its first call with %q", res, err, want)
	}
	rows, err := r.pg.PlanProofs(ctx, r.plan())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, pp := range rows {
		got = append(got, fmt.Sprintf("%s %s %d %q", pp.ID, pp.State, pp.Repairs, pp.ReturnNote))
	}
	if w := []string{`no_go_pin stored 0 ""`, `key_log okayed 1 "` + note + `"`, `door_key dropped 0 ""`}; !slices.Equal(got, w) {
		t.Fatalf("rows %q, want %q", got, w)
	}
	if ended, err := r.pg.CaseByID(ctx, found[0].ID); err != nil || ended.Status != cases.CaseResolved {
		t.Fatalf("the ask = %+v, %v; want it resolved", ended, err)
	}
}

// A settle of a proof_cannot_pass ask names every test it keeps: one that
// names none, leaves holdout 3 out, or names one the ask does not hold is
// refused with the answers that take the missing ones off the plan or send
// them back, and the ask stays open. The agent's full list ends the ask
// with every row as it was.
func TestASettleOfTheAskNamesEveryTestItKeeps(t *testing.T) {
	r, found := cannotPassAsk(t)
	ctx := context.Background()
	before := r.rowStates(t)
	settle := func(args map[string]any) error {
		_, err := r.runner.Act(ctx, factoryd.ActInput{TaskID: r.plan(), CaseID: found[0].ID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2, Hold: true,
			Res: cases.Resolution{Action: cases.ActSettle, Args: args}})
		return err
	}
	for _, refused := range []struct {
		args map[string]any
		want string
	}{
		{nil, "`settle` keeps every test of this ask, and your list leaves out holdout 1, holdout 2 and holdout 3. To take them off the plan, answer `drop_promise` with `holdouts` [1, 2, 3]. " +
			"To send their tests back to the prover, answer `return_test` with `holdouts` [1, 2, 3] and a note. To keep them, add them to the list, and the factory agent may take "},
		{map[string]any{"holdouts": []any{1.0, 2.0}}, "`settle` keeps every test of this ask, and your list leaves out holdout 3. To take it off the plan, answer `drop_promise` with `holdouts` [3]: the others stay. " +
			"To send its test back to the prover, answer `return_test` with `holdouts` [3] and a note. To keep it, add it to the list, and the factory agent may take "},
		{map[string]any{"holdouts": []any{1.0, 2.0, 3.0, 4.0}}, "this ask names no extra promise holdout 4: list in `holdouts` the numbers of the tests to keep among holdout 1, holdout 2 and holdout 3"},
		{map[string]any{"holdouts": "all"}, "this answer's `holdouts` is no list of integers: list in it the numbers of the tests to keep among holdout 1, holdout 2 and holdout 3, such as [1] for holdout 1"},
	} {
		if err := settle(refused.args); err == nil || !strings.HasPrefix(err.Error(), refused.want) {
			t.Errorf("args %v: %v; want the refusal %q", refused.args, err, refused.want)
		}
	}
	if c, err := r.pg.CaseByID(ctx, found[0].ID); err != nil || c.Status == cases.CaseResolved {
		t.Fatalf("the ask after the refusals = %+v, %v; want it open", c, err)
	}
	if err := settle(map[string]any{"holdouts": []any{3.0, 1.0, 2.0}}); err != nil {
		t.Fatalf("the settle that names all three = %v, want it taken", err)
	}
	if c, err := r.pg.CaseByID(ctx, found[0].ID); err != nil || c.Status != cases.CaseResolved || c.Resolution.Action != cases.ActSettle {
		t.Fatalf("the ask = %+v, %v; want it resolved with settle", c, err)
	}
	if got := r.rowStates(t); !slices.Equal(got, before) {
		t.Fatalf("rows after the settle = %q, want %q", got, before)
	}
}

// The human's press of the ask's settle names all three tests, and Act
// takes it; the same press with one number gone is refused.
func TestTheHumansSettleOfTheAskNamesItsTests(t *testing.T) {
	r, found := cannotPassAsk(t)
	facts := cases.Facts{CaseFacts: cases.FactsOf(found[0])}
	face := factoryd.FaceOf(found[0], facts)
	i := slices.IndexFunc(face.Answers, func(a cases.Answer) bool { return a.Action == cases.ActSettle })
	if i < 0 {
		t.Fatalf("the face offers %+v, want a settle among them", face.Answers)
	}
	press := func(values map[string]string) error {
		res, err := face.Answers[i].Press(facts, values, "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.runner.Act(context.Background(), factoryd.ActInput{TaskID: r.plan(), CaseID: found[0].ID, By: "sebastian", Rung: 3, Res: res})
		return err
	}
	if err := press(map[string]string{"holdouts": "1 3"}); err == nil || !strings.HasPrefix(err.Error(), "`settle` keeps every test of this ask, and your list leaves out holdout 2. ") {
		t.Fatalf("a press of 1 and 3 = %v, want it refused for holdout 2", err)
	}
	if err := press(nil); err != nil {
		t.Fatalf("the press = %v, want it taken", err)
	}
	if c, err := r.pg.CaseByID(context.Background(), found[0].ID); err != nil || c.Status != cases.CaseResolved {
		t.Fatalf("the ask = %+v, %v; want it resolved", c, err)
	}
}
