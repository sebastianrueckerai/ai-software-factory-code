package gates_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// This file runs over the criteria gate's rig (gateRigBase and its cluster).

// boardsPlan is the measured whiteboard case in small: test-board-routes
// ("routes") carries boards_crud_routes alone and revision_conflict_routes
// with board-images ("images"), and the integration card cites both and
// lists no directory that holds their suite.
func boardsPlan() plans.Plan {
	item := func(id string) plans.PlanItem { return plans.PlanItem{Criterion: id, Text: "the item of " + id} }
	return plans.Plan{Summary: "s", Criteria: []plans.PlanCriterion{
		carriedCriterion("boards_crud_routes", "./internal/server", "TestBoardsCRUD"),
		carriedCriterion("revision_conflict_routes", "./internal/server", "TestRevisionConflict"),
	}, Cards: []plans.PlanCard{
		{Key: "routes", Role: kernel.RoleFeature, Title: "t", Brief: "b", Directories: []string{"internal/server", "cmd/server"},
			Acceptance: []plans.PlanItem{item("boards_crud_routes"), item("revision_conflict_routes")}},
		{Key: "images", Role: kernel.RoleFeature, Title: "t", Brief: "b", Directories: []string{"internal/server", "internal/store"},
			Acceptance: []plans.PlanItem{item("revision_conflict_routes")}},
		{Key: "integ", Role: kernel.RoleIntegration, Title: "t", Brief: "b", Directories: []string{"acceptance", "docs"},
			Acceptance: []plans.PlanItem{item("boards_crud_routes"), item("revision_conflict_routes")}},
	}}
}

// boardsRig is the rig with boardsPlan, card t1 its card key in review,
// and the plan's other feature card other in status, merged when merge
// names a commit.
func boardsRig(t *testing.T, key, other, status, merge string) *gateRig {
	t.Helper()
	g := gateRigBase(t, false, nil)
	g.plan(boardsPlan())
	g.card(key, "in-review")
	k := kernel.Task{ID: "t-" + other, Kind: "agent", Track: "direct", Status: status, Repository: repoFull, Source: kernel.SourcePlan, Parent: gateRigPlan,
		PlanKey: other, Objective: other, BudgetEUR: 5, RequiredCapabilities: []string{policy.ClassCoder}}
	if err := g.pg.CreateTask(t.Context(), k); err != nil {
		t.Fatal(err)
	}
	if merge != "" {
		if err := g.pg.SetTaskMergeCommit(t.Context(), k.ID, merge); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

// posted wants the one list the proofs pod was handed to be want.
func (g *gateRig) postedList(want []harness.Proof) {
	g.t.Helper()
	var list []harness.Proof
	if len(g.worker.lists) != 1 || json.Unmarshal([]byte(g.worker.lists[0]), &list) != nil || !reflect.DeepEqual(list, want) {
		g.t.Fatalf("posted lists = %q, want %+v", g.worker.lists, want)
	}
}

// missingRun is a run of check test whose report holds no test of the
// entry's name.
func missingRun(t *testing.T, id string) harness.ProofRun {
	return harness.ProofRun{ID: id, Started: true, Exit: 1, Report: proofGzip(t, proofJunit(`<testcase name="TestServer"></testcase>`))}
}

const boardsCRUDMissing = "criterion boards_crud_routes: no test TestBoardsCRUD in ./internal/server. The runner of this suite found no test of that name. " +
	"Write a test with exactly the name TestBoardsCRUD where the runner of ./internal/server finds it, to the criterion's inputs and expected numbers, and make it pass. " +
	"If that runner can never find such a name there, the criterion is at fault and not your work: say so with `escalate`, and the card's judge can send the plan back to the planner.\n" +
	"The criterion: claim of boards_crud_routes. Inputs: inputs of boards_crud_routes. Expected: expected of boards_crud_routes."

const conflictMissing = "criterion revision_conflict_routes: no test TestRevisionConflict in ./internal/server. The runner of this suite found no test of that name. " +
	"Write a test with exactly the name TestRevisionConflict where the runner of ./internal/server finds it, to the criterion's inputs and expected numbers, and make it pass. " +
	"If that runner can never find such a name there, the criterion is at fault and not your work: say so with `escalate`, and the card's judge can send the plan back to the planner.\n" +
	"The criterion: claim of revision_conflict_routes. Inputs: inputs of revision_conflict_routes. Expected: expected of revision_conflict_routes."

// A card that carries boards_crud_routes alone is held on its head while
// TestBoardsCRUD is not in ./internal/server, and goes on once it passes.
// revision_conflict_routes, which images still has to merge, runs no test
// on this card. No run writes a verdict row: those are the integration
// card's.
func TestACardIsHeldOnTheTestOfACriterionItCarriesLast(t *testing.T) {
	crud := []harness.Proof{{ID: "boards_crud_routes", Suite: "./internal/server", Name: "TestBoardsCRUD"}}
	t.Run("no test of its name holds the merge", func(t *testing.T) {
		r := boardsRig(t, "routes", "images", "running", "")
		r.cluster.script(podRuns(proofLog(missingRun(t, "boards_crud_routes"))))
		res, err := r.gate()
		if err != nil || !reflect.DeepEqual(res.Findings, []string{boardsCRUDMissing}) || len(res.Card) != 0 || res.Skipped != "" || res.Escalate != "" || res.Stand != nil {
			t.Fatalf("result = %+v, %v; want the one finding\n%s", res, err, boardsCRUDMissing)
		}
		r.postedList(crud)
		if rows := r.verdicts("t1"); len(rows) != 0 {
			t.Fatalf("rows = %+v, want none", rows)
		}
		if p := r.g5proofsOf(); len(p) != 1 || p[0]["id"] != "boards_crud_routes" || p[0]["not_found"] != true || p[0]["not_run"] != nil || p[0]["met"] != false {
			t.Fatalf("the line's proofs = %v, want boards_crud_routes not found", p)
		}
	})
	t.Run("a check that says why the name can never run shows it to the builder", func(t *testing.T) {
		r := boardsRig(t, "routes", "images", "running", "")
		r.cluster.script(podRuns(proofLog(harness.ProofRun{ID: "boards_crud_routes", Started: true, Exit: 1,
			Output: "the check starts\nTestBoardsCRUD can never run here\n", Report: proofGzip(t, "<testsuites></testsuites>\n")})))
		res, err := r.gate()
		if want := boardsCRUDMissing + "\nIts output:\n" + gateresults.Fenced("the check starts\nTestBoardsCRUD can never run here\n"); err != nil || !reflect.DeepEqual(res.Findings, []string{want}) {
			t.Fatalf("result = %+v, %v; want the one finding\n%s", res, err, want)
		}
		if p := r.g5proofsOf(); len(p) != 1 || p[0]["not_found"] != true || p[0]["message"] != "TestBoardsCRUD can never run here" {
			t.Fatalf("the line's proofs = %v, want boards_crud_routes not found, with the last line of its run", p)
		}
	})
	t.Run("a suite that does not build is the builder's to fix and no missing name", func(t *testing.T) {
		r := boardsRig(t, "routes", "images", "running", "")
		broken := missingRun(t, "boards_crud_routes")
		broken.Report = proofGzip(t, proofJunit(`<testcase name="TestMain"><failure message="Failed">setup failed</failure></testcase>`))
		r.cluster.script(podRuns(proofLog(broken)))
		res, err := r.gate()
		if err != nil || len(res.Findings) != 1 || !strings.Contains(res.Findings[0], "write its test TestBoardsCRUD in ./internal/server") {
			t.Fatalf("result = %+v, %v; want the one finding to write the test", res, err)
		}
		if p := r.g5proofsOf(); len(p) != 1 || p[0]["outcome"] != "missing" || p[0]["not_found"] != nil {
			t.Fatalf("the line's proofs = %v, want boards_crud_routes missing and not marked not found", p)
		}
	})
	t.Run("the test passing lets it go on", func(t *testing.T) {
		r := boardsRig(t, "routes", "images", "running", "")
		r.cluster.script(podRuns(proofLog(passCriterion(t, "boards_crud_routes", "TestBoardsCRUD"))))
		res, err := r.gate()
		if err != nil || len(res.Findings) != 0 || len(res.Card) != 0 || res.Skipped != "" || res.Escalate != "" {
			t.Fatalf("result = %+v, %v; want no finding", res, err)
		}
		r.postedList(crud)
		if rows := r.verdicts("t1"); len(rows) != 0 {
			t.Fatalf("rows = %+v, want none", rows)
		}
	})
}

// revision_conflict_routes waits for its last carrier: images is not held
// for it while routes still has to merge, and is once routes merged; a
// carrier that ended without a merge waits for nothing.
func TestTheLastCarrierToMergeRunsASharedCriterionsTest(t *testing.T) {
	conflict := []harness.Proof{{ID: "revision_conflict_routes", Suite: "./internal/server", Name: "TestRevisionConflict"}}
	t.Run("routes still to merge", func(t *testing.T) {
		r := boardsRig(t, "images", "routes", "in-review", "")
		res, err := r.gate()
		if err != nil || len(res.Findings) != 0 || res.Skipped != "the card carries no criterion's test that waits for it" || len(r.cluster.created()) != 0 {
			t.Fatalf("result = %+v, %v, pods %v; want skipped with no pod", res, err, r.cluster.created())
		}
	})
	for name, tc := range map[string]struct{ status, merge string }{
		"routes merged":                 {"done", "m-routes"},
		"routes closed without a merge": {"closed", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := boardsRig(t, "images", "routes", tc.status, tc.merge)
			r.cluster.script(podRuns(proofLog(missingRun(t, "revision_conflict_routes"))))
			res, err := r.gate()
			want := conflictMissing
			if err != nil || !reflect.DeepEqual(res.Findings, []string{want}) {
				t.Fatalf("result = %+v, %v; want the one finding\n%s", res, err, want)
			}
			r.postedList(conflict)
		})
	}
}

// The integration card's gate stays the one that judges: on the
// assembled head it runs every criterion's test and writes a row of each.
func TestTheIntegrationCardsGateJudgesEveryCriterion(t *testing.T) {
	r := boardsRig(t, "integ", "routes", "done", "m-routes")
	r.cluster.script(podRuns(proofLog(passCriterion(t, "boards_crud_routes", "TestBoardsCRUD"), missingRun(t, "revision_conflict_routes"))))
	res, err := r.gate()
	const line = "criterion revision_conflict_routes: no test TestRevisionConflict in ./internal/server"
	if err != nil || !reflect.DeepEqual(res.Findings, []string{conflictMissing}) {
		t.Fatalf("result = %+v, %v; want the finding %q", res, err, conflictMissing)
	}
	r.postedList([]harness.Proof{{ID: "boards_crud_routes", Suite: "./internal/server", Name: "TestBoardsCRUD"},
		{ID: "revision_conflict_routes", Suite: "./internal/server", Name: "TestRevisionConflict"}})
	rows := r.verdicts("t1")
	if len(rows) != 2 || rows[0].Criterion != "boards_crud_routes" || rows[0].Verdict != "met" || rows[1].Criterion != "revision_conflict_routes" || rows[1].Verdict != "unmet" || rows[1].Evidence != line {
		t.Fatalf("rows = %+v, want boards_crud_routes met and revision_conflict_routes unmet on %q", rows, line)
	}
}

// The tests a card carries that are due are what the merge turn reads: in
// a turn, merges are one at a time, so of two carriers that passed their
// gates while each saw the other still to merge, the second to merge
// finds the first merged and the shared criterion due. images carries
// revision_conflict_routes: none is due while routes has still to merge,
// and it is once routes merged. The gate's run names what it ran; the
// integration card carries nothing it reads there.
func TestTheMergeTurnReadsTheCarriedTestsDueNow(t *testing.T) {
	due := func(r *gateRig) []string {
		t.Helper()
		ids, err := run[[]string](t, r.rig, stepnames.ActivityCarriedDue, r.task)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if got := due(boardsRig(t, "images", "routes", "in-review", "")); len(got) != 0 {
		t.Fatalf("due while routes still has to merge = %v, want none", got)
	}
	r := boardsRig(t, "images", "routes", "done", "m-routes")
	if got := due(r); !reflect.DeepEqual(got, []string{"revision_conflict_routes"}) {
		t.Fatalf("due once routes merged = %v, want [revision_conflict_routes]", got)
	}
	r.cluster.script(podRuns(proofLog(passCriterion(t, "revision_conflict_routes", "TestRevisionConflict"))))
	if res, err := r.gate(); err != nil || len(res.Findings) != 0 || !reflect.DeepEqual(res.Carried, []string{"revision_conflict_routes"}) {
		t.Fatalf("the gate = %+v, %v; want no finding and revision_conflict_routes carried", res, err)
	}
	if got := due(boardsRig(t, "integ", "routes", "done", "m-routes")); len(got) != 0 {
		t.Fatalf("due on the integration card = %v, want none", got)
	}
}
