package digest_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	flagSizeBoundCode = "package size_bound\n\nfunc TestSizeBound(t *testing.T) {}\n"
	flagSizeBoundMsg  = "Failed\n=== RUN   TestSizeBound\n    size_bound_test.go:12: want 3.75, got 3.5\n--- FAIL: TestSizeBound (0.00s)"
)

// flagPlan is a plan of six test or invariant or judgement criteria, a human criterion, an
// integration card integ and a feature card sizes.
func flagPlan() factoryd.Plan {
	test := func(id string) factoryd.PlanCriterion {
		return factoryd.PlanCriterion{ID: id, Kind: factoryd.CriterionTest, Claim: "c", Inputs: "i", Expected: "e"}
	}
	return factoryd.Plan{
		Criteria: []factoryd.PlanCriterion{test("size_bound"), test("group_open"), test("door"), test("no_proof"),
			{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."},
			{ID: "judged", Kind: factoryd.CriterionJudgement, Claim: "j", Inputs: "i", Prompt: "p"},
			{ID: "pages_ok", Kind: factoryd.CriterionHuman, Claim: "The help page names every panel", Inputs: "the help page", Expected: "every panel"}},
		Cards: []factoryd.PlanCard{{Key: "integ", Role: factoryd.RoleIntegration, Title: "integrate", Brief: "b"},
			{Key: "sizes", Role: factoryd.RoleFeature, Title: "sizes", Brief: "b"}},
	}
}

// flagPlanCard is card t1410 as plan1's card under key, plan1 done with flagPlan as its revision 1.
func flagPlanCard(t *testing.T, now int, key string, change func(*kernel.Task)) *digestWorld {
	t.Helper()
	g := bareDigest(t, now)
	g.task(kernel.Task{ID: "plan1", Kind: "agent", Repository: "sf/app", IssueNumber: 1340, Track: policy.TrackPlan, Status: "done", PlanName: "blind proofs"})
	g.card(func(c *kernel.Task) {
		c.Source, c.Parent, c.PlanKey = factoryd.SourcePlan, "plan1", key
		if change != nil {
			change(c)
		}
	})
	if _, err := g.pg.AddPlanRevision(t.Context(), "plan1", mustJSON(flagPlan()), "r1"); err != nil {
		t.Fatal(err)
	}
	return g
}

// The digest of the successor that carries the integration card's key counts the plan's
// criteria and reads their rows on the integration card. At its approval the test criterion
// no row holds flags, and a human criterion does not.
func TestADigestOfASuccessorReadsTheIntegrationCardsRows(t *testing.T) {
	g := flagPlanCard(t, 60, "integ", func(c *kernel.Task) {
		c.Source, c.Status, c.Gate = factoryd.SourceSuccessor, "in-review", factoryd.GateApproval
	})
	g.task(kernel.Task{ID: "t-int", Kind: "agent", Repository: "sf/app", IssueNumber: 1400, Source: factoryd.SourcePlan, Parent: "plan1", PlanKey: "integ", Status: "failed"})
	var rows []factoryd.CriterionVerdict
	for _, c := range flagPlan().Criteria {
		if c.ID != "pages_ok" && c.ID != "group_open" {
			rows = append(rows, factoryd.CriterionVerdict{Criterion: c.ID, Verdict: "met", Kind: c.Kind})
		}
	}
	if err := g.pg.PutCriteriaVerdicts(t.Context(), "t-int", factoryd.CriteriaSourceGate, factoryd.FactoryDecider, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.PutPlanProofs(t.Context(), "plan1", 1, []factoryd.PlanProof{{Idx: 1, Origin: factoryd.ProofOriginCriterion, Criterion: "group_open", ID: "group_open",
		State: factoryd.ProofStored, Suite: "proofs/group_open", Name: "TestGroupOpen", Path: "proofs/group_open/group_open_test.go", Code: "package group_open"}}); err != nil {
		t.Fatal(err)
	}
	d := g.digest()
	if want := []factoryd.DigestFlag{{Name: "criterion_unproven", Detail: "group_open"}}; d.Head.Criteria != 7 || !slices.Equal(d.Flags, want) {
		t.Fatalf("Head criteria %d, flags %+v; want 7 and %+v", d.Head.Criteria, d.Flags, want)
	}
}

// The gate's line with states counts blind and open, a proof's opening is a step with its
// failure, and a met gate row names the state it met in.
func TestADigestShowsTheBlindTryAndTheOpening(t *testing.T) {
	g := flagPlanCard(t, 60, "integ", nil)
	blindMet := func(id string) map[string]any {
		p := flagProof(id, factoryd.CriterionTest, "./"+id, "Test"+id, "passed", true, "criterion "+id+": Test"+id+" in ./"+id+" passed", "")
		p["state"] = "blind"
		return p
	}
	sizeBound := flagProof("size_bound", factoryd.CriterionTest, "./proofs/size_bound", "TestSizeBound", "failed", false,
		"criterion size_bound: TestSizeBound in ./proofs/size_bound failed: want 3.75, got 3.5", flagSizeBoundMsg)
	sizeBound["state"] = "blind"
	door := flagProof("door", factoryd.CriterionTest, "./proofs/door", "TestDoor", "failed", false,
		"criterion door: TestDoor in ./proofs/door failed", "Failed\n--- FAIL: TestDoor (0.00s)")
	door["state"] = "blind"
	groupOpen := flagProof("group_open", factoryd.CriterionTest, "./acceptance", "TestGroupOpen", "passed", true,
		"criterion group_open: TestGroupOpen in ./acceptance passed", "")
	groupOpen["state"], groupOpen["changed"], groupOpen["path"] = "open", true, "acceptance/group_open_test.go"
	g.line(30, "gate_criteria", map[string]any{"pr": 12, "commit": "8e3a1b0c9d",
		"proofs": []map[string]any{blindMet("t_a"), blindMet("t_b"), blindMet("t_c"), blindMet("t_d"), blindMet("t_e"), blindMet("t_f"), sizeBound, door, groupOpen,
			flagProof("all_green", factoryd.CriterionInvariant, "./...", "", "passed", true, "criterion all_green: suite ./... passed", "")},
		"opened": []string{"size_bound", "door"}})
	g.event(31, factoryd.EventProofOpened, factoryd.FactoryDecider, map[string]any{"criterion": "size_bound", "head": "8e3a1b0c9d", "outcome": "failed",
		"message": flagSizeBoundMsg, "path": "proofs/size_bound/size_bound_test.go", "suite": "./proofs/size_bound",
		"name": "TestSizeBound", "code": flagSizeBoundCode, "at_main": "failed", "at_main_output": "Failed\nwant 400, got 404"})
	g.event(32, factoryd.EventProofOpened, factoryd.FactoryDecider, map[string]any{"criterion": "reads_calm", "head": "8e3a1b0c9d",
		"outcome": "no artifact", "message": "Failed\npanic: no page", "path": "proofs/reads_calm/reads_calm_test.go",
		"suite": "./proofs/reads_calm", "name": "TestReadsCalm", "code": "package reads_calm"})
	if err := g.pg.PutCriteriaVerdicts(t.Context(), cardID, factoryd.CriteriaSourceGate, factoryd.FactoryDecider, []factoryd.CriterionVerdict{
		{Criterion: "size_bound", Kind: factoryd.CriterionTest, Verdict: "unmet", Evidence: "blind: criterion size_bound: TestSizeBound in ./proofs/size_bound failed: want 3.75, got 3.5"},
		{Criterion: "group_open", Kind: factoryd.CriterionTest, Verdict: "met", Evidence: "open: criterion group_open: TestGroupOpen in ./acceptance passed"},
		{Criterion: "t_a", Kind: factoryd.CriterionTest, Verdict: "met", Evidence: "blind: criterion t_a: Testt_a in ./t_a passed"}}); err != nil {
		t.Fatal(err)
	}
	exec(t, g.pg, `UPDATE criteria_verdicts SET created_at = $2 WHERE task_id = $1`, cardID, g.at(31).Add(30*time.Second))
	d := g.digest()
	if got, want := d.Steps[1].Outcome, "at 8e3a1b0: blind 6 met 2 opened, open 1 met, invariant ./... green"; got != want {
		t.Fatalf("proofs outcome = %q, want %q", got, want)
	}
	for i, w := range []factoryd.DigestStep{
		{Kind: "opened", Actor: "gate", Outcome: "size_bound: red at 8e3a1b0: want 3.75, got 3.5"},
		{Kind: "criteria", Actor: "gate", Outcome: "group_open met (open), size_bound unmet, t_a met (blind)"},
		{Kind: "opened", Actor: "gate", Outcome: "reads_calm: no artifact at 8e3a1b0: panic: no page"},
	} {
		if s := d.Steps[i+2]; s.Kind != w.Kind || s.Actor != w.Actor || s.Outcome != w.Outcome {
			t.Fatalf("step %d = %+v, want %+v", i+3, s, w)
		}
	}
	opened := flagCardStep(g, 3)
	for _, w := range []string{"size_bound opened at 8e3a1b0c9d: failed\n" +
		"TestSizeBound in ./proofs/size_bound at proofs/size_bound/size_bound_test.go\ncode:\n  package size_bound\n",
		"output:\n  Failed\n  === RUN   TestSizeBound\n", "at main when filed: failed\n  Failed\n  want 400, got 404\n"} {
		if !strings.Contains(opened, w) {
			t.Fatalf("CardStep(3) =\n%s\nwant it to hold\n%s", opened, w)
		}
	}
	if w, proofs := "group_open met (open) changed: criterion group_open: TestGroupOpen in ./acceptance passed", flagCardStep(g, 2); !strings.Contains(proofs, w) {
		t.Fatalf("CardStep(2) =\n%s\nwant it to hold\n%s", proofs, w)
	}
}

// A failed proof's package output can name a passing sibling before the failing test. The
// opening's step names the failing test's line.
func TestAnOpeningNamesTheFailingTestNotAPassingSibling(t *testing.T) {
	g := newDigest(t, 60, nil)
	g.event(31, factoryd.EventProofOpened, factoryd.FactoryDecider, map[string]any{"criterion": "door", "head": "8e3a1b0c9d", "outcome": "failed",
		"message": "Failed\n--- PASS: TestOther (0.01s)\n--- FAIL: TestDoor (0.00s)\n    door_test.go:12: the door did not open",
		"path":    "proofs/door/door_test.go", "suite": "./proofs/door", "name": "TestDoor", "code": "package door"})
	d := g.digest()
	if want := "door: red at 8e3a1b0: the door did not open"; len(d.Steps) != 2 || d.Steps[1].Kind != "opened" || d.Steps[1].Outcome != want {
		t.Fatalf("Steps = %+v, want an opened step %q", d.Steps, want)
	}
}
