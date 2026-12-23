package proofs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

func TestTheJudgmentStoresEachJudgment(t *testing.T) {
	hold := holdout(1, "key_log", "Every key turn lands in the log")
	hold.Result, hold.Output, hold.Flag = "missing", "undefined: keys.Log", factoryd.ProofFlagUnrunnable
	r := judgedRig(t, "done", []gateresults.PlanProof{stored("size_bound", "failed", redMessage), stored("door", "failed", redMessage), stored("reads_calm", "passed", "ok")}, hold)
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
	for _, w := range []string{"Lay out internal/server.New", `"stages":[{"id":"doors","title":"Doors that open","summary":"A door opens for its key."},{"id":"logs","title":"The key log","summary":"Each turn of a key is logged.","after":["doors"]}]`, `"code":"package door"`, `"output":"Failed\nwant 400, got 404"`,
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
