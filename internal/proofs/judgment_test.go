package proofs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
// can_pass, its old flag unrunnable), is unjudged by that question alone:
// the pass judges it again, the old flag unread, and stores the answer.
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
	if _, err := r.pg.DB().ExecContext(ctx, `UPDATE plan_proofs SET flag = 'unrunnable' WHERE task_id = $1 AND idx = 1`, r.plan()); err != nil {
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
			"The review model judged that the plan's cards cannot make it pass: it needs a change in code that no card of the plan changes. " +
			"The review model found: At main 8 files hold a Go version, and no card of the plan changes them. " +
			"It recommends: Add a card that moves the 8 files to the pin.",
		"The extra promise: \u201cEvery key turn lands in the log\u201d. \u201cEvery key turn lands in the log\u201d: It did not build or ran no test of its name at main: main lacks code the test calls, as when a later card of its stage adds it, or the test is broken. " +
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
	res, err := r.runner.Act(ctx, factoryd.ActInput{TaskID: r.plan(), CaseID: found[0].ID, By: "sebastian", Rung: 3, Res: cases.Resolution{Action: cases.ActDropPromise}})
	want := fmt.Sprintf("Took 1 extra promise off plan #%d: no test of it runs at the gate. A criteria gate found the extra promise \"Every key turn lands in the log\" met already, so the plan keeps it.", plan.IssueNumber)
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
// its sessions could not make pass, asks a human: the ask offers the drop
// of that promise, and the drop takes it off the plan and tells the card's
// next session to delete its test, which the checks would still run.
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
		Problem: "check-in: goal_conflict: 1 repo test still red on a route this card may not build", Facts: map[string]any{"reason_kind": "goal_conflict"}})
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
	drop, _ := cases.ActionByName(cases.ActDropPromise)
	if !slices.Equal(f.Holdouts, []int{1}) || drop.Refusal(f, 3, cases.Resolution{Action: cases.ActDropPromise}) != "" {
		t.Fatalf("holdouts %v, the drop refused: %q; want [1] and the drop offered", f.Holdouts, drop.Refusal(f, 3, cases.Resolution{Action: cases.ActDropPromise}))
	}
	face := factoryd.FaceOf(c, cases.Facts{CaseFacts: f})
	if !slices.ContainsFunc(slices.Concat(face.Answers, face.More), func(a cases.Answer) bool { return a.Label == "Drop what cannot pass" }) {
		t.Fatalf("the face offers %+v, want Drop what cannot pass among them", slices.Concat(face.Answers, face.More))
	}
	plan := r.planTask(t)
	res, err := r.runner.Act(ctx, factoryd.ActInput{TaskID: card, CaseID: c.ID, By: "sebastian", Rung: 3, Res: cases.Resolution{Action: cases.ActDropPromise}})
	want := fmt.Sprintf("Took 1 extra promise off plan #%d: no test of it runs at the gate. The card's next session deletes its test from its branch.", plan.IssueNumber)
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
	note := "The extra promises of these tests are off the plan, and the criteria gate no longer runs them, but the checks run every test of the branch: delete this file, and change nothing else for them: proofs/key_log/key_log_test.go."
	if ended.Resolution == nil || ended.Resolution.Reason != note {
		t.Fatalf("the resolution %+v, want the session's note %q", ended.Resolution, note)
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
