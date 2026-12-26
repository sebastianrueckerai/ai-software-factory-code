package digest_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// flagPlan is a plan of six test or invariant or judgement criteria, a human criterion, an
// integration card integ and a feature card sizes.
func flagPlan() plans.Plan {
	test := func(id string) plans.PlanCriterion {
		return plans.PlanCriterion{ID: id, Kind: plans.CriterionTest, Claim: "c", Inputs: "i", Expected: "e"}
	}
	return plans.Plan{
		Criteria: []plans.PlanCriterion{test("size_bound"), test("group_open"), test("door"), test("no_proof"),
			{ID: "all_green", Kind: plans.CriterionInvariant, Suite: "./..."},
			{ID: "judged", Kind: plans.CriterionJudgement, Claim: "j", Inputs: "i", Prompt: "p"},
			{ID: "pages_ok", Kind: plans.CriterionHuman, Claim: "The help page names every panel", Inputs: "the help page", Expected: "every panel"}},
		Cards: []plans.PlanCard{{Key: "integ", Role: kernel.RoleIntegration, Title: "integrate", Brief: "b"},
			{Key: "sizes", Role: kernel.RoleFeature, Title: "sizes", Brief: "b"}},
	}
}

// flagPlanCard is card t1410 as plan1's card under key, plan1 done with flagPlan as its revision 1.
func flagPlanCard(t *testing.T, now int, key string, change func(*kernel.Task)) *digestWorld {
	t.Helper()
	g := bareDigest(t, now)
	g.task(kernel.Task{ID: "plan1", Kind: "agent", Repository: "sf/app", IssueNumber: 1340, Track: policy.TrackPlan, Status: "done", PlanName: "blind proofs"})
	g.card(func(c *kernel.Task) {
		c.Source, c.Parent, c.PlanKey = kernel.SourcePlan, "plan1", key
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
		c.Source, c.Status, c.Gate = kernel.SourceSuccessor, "in-review", gateresults.GateApproval
	})
	g.task(kernel.Task{ID: "t-int", Kind: "agent", Repository: "sf/app", IssueNumber: 1400, Source: kernel.SourcePlan, Parent: "plan1", PlanKey: "integ", Status: "failed"})
	var rows []gateresults.CriterionVerdict
	for _, c := range flagPlan().Criteria {
		if c.ID != "pages_ok" && c.ID != "group_open" {
			rows = append(rows, gateresults.CriterionVerdict{Criterion: c.ID, Verdict: "met", Kind: c.Kind})
		}
	}
	if err := g.pg.PutCriteriaVerdicts(t.Context(), "t-int", factoryd.CriteriaSourceGate, kernel.FactoryDecider, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.PutPlanProofs(t.Context(), "plan1", 1, []gateresults.PlanProof{{Idx: 1, Origin: gateresults.ProofOriginCriterion, Criterion: "group_open", ID: "group_open",
		Claim: "c", Inputs: "i", Expected: "e", State: gateresults.ProofStored, Suite: "proofs/group_open", Name: "TestGroupOpen", Path: "proofs/group_open/group_open_test.go", Code: "package group_open"}}); err != nil {
		t.Fatal(err)
	}
	d := g.digest()
	if want := []carddigest.DigestFlag{{Name: "criterion_unproven", Detail: "group_open"}}; d.Head.Criteria != 7 || !slices.Equal(d.Flags, want) {
		t.Fatalf("Head criteria %d, flags %+v; want 7 and %+v", d.Head.Criteria, d.Flags, want)
	}
}

// stagedProofPlan is plan t1410, done, with nine test criteria: revision 1
// cuts stage one, four criteria and its foundation card base1; revision 2
// cuts stage two, five criteria more and its feature card feat2. The four
// proofs of stage one are stored, base1 is filed at minute 0 and done, and
// feat2 is filed at minute feat2 unless it is negative. prover is the
// plan's prover task with its status and revision, none when its status
// is "".
func stagedProofPlan(t *testing.T, now, feat2 int, prover string, revision int) *digestWorld {
	t.Helper()
	g := bareDigest(t, now)
	g.card(func(c *kernel.Task) { c.Track, c.Status = policy.TrackPlan, "done" })
	test := func(i int, stage string) plans.PlanCriterion {
		id := fmt.Sprintf("c%d", i)
		return plans.PlanCriterion{ID: id, Kind: plans.CriterionTest, Claim: "claim " + id, Inputs: "inputs " + id, Expected: "expected " + id, Stage: stage}
	}
	p := plans.Plan{Stage: "one", Stages: []plans.Stage{{ID: "one", Title: "One"}, {ID: "two", Title: "Two"}},
		Cards: []plans.PlanCard{{Key: "base1", Role: kernel.RoleFoundation, Title: "base", Brief: "b", Stage: "one"}}}
	var rows []gateresults.PlanProof
	for i := 1; i <= 4; i++ {
		c := test(i, "one")
		p.Criteria = append(p.Criteria, c)
		rows = append(rows, gateresults.PlanProof{Idx: i, Origin: gateresults.ProofOriginCriterion, Criterion: c.ID, ID: c.ID, Claim: c.Claim, Inputs: c.Inputs, Expected: c.Expected,
			State: gateresults.ProofStored, Suite: "proofs/" + c.ID, Name: "Test" + c.ID, Path: "proofs/" + c.ID + "/a_test.go", Code: "package " + c.ID})
	}
	if _, err := g.pg.AddPlanRevision(t.Context(), cardID, mustJSON(p), "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.PutPlanProofs(t.Context(), cardID, 1, rows); err != nil {
		t.Fatal(err)
	}
	p.Stage = "two"
	for i := 5; i <= 9; i++ {
		p.Criteria = append(p.Criteria, test(i, "two"))
	}
	p.Cards = append(p.Cards, plans.PlanCard{Key: "feat2", Role: kernel.RoleFeature, Title: "feat", Brief: "b", Stage: "two"})
	if _, err := g.pg.AddPlanRevision(t.Context(), cardID, mustJSON(p), "r2"); err != nil {
		t.Fatal(err)
	}
	g.task(kernel.Task{ID: "t-base1", Kind: "agent", Repository: "sf/app", IssueNumber: 1411, Source: kernel.SourcePlan, Parent: cardID, PlanKey: "base1", Status: "done", CreatedAt: g.at(0)})
	if feat2 >= 0 {
		g.task(kernel.Task{ID: "t-feat2", Kind: "agent", Repository: "sf/app", IssueNumber: 1412, Source: kernel.SourcePlan, Parent: cardID, PlanKey: "feat2", Status: "queued", CreatedAt: g.at(feat2)})
	}
	if prover != "" {
		g.task(kernel.Task{ID: "t-prover", Kind: "agent", Repository: "sf/app", Source: kernel.SourceProver, Parent: cardID, Status: prover, CreatedAt: g.at(1)})
		if err := g.pg.SetTaskPlanRevision(t.Context(), "t-prover", revision); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

// proofsMissing are d's proofs_missing flags.
func proofsMissing(d carddigest.CardDigest) []carddigest.DigestFlag {
	return slices.DeleteFunc(slices.Clone(d.Flags), func(f carddigest.DigestFlag) bool { return f.Name != "proofs_missing" })
}

// A staged plan whose prover ended for revision 1 owes five proofs of
// revision 2's stage two: the prover runs again (proverAgain), and no card
// of stage two is filed, so its prover is not due yet: no flag, though
// stage one's card was filed five hours ago.
func TestAProverThatRunsAgainForTheNewestRevisionRaisesNoProofsMissing(t *testing.T) {
	g := stagedProofPlan(t, 300, -1, "done", 1)
	if got := proofsMissing(g.digest()); len(got) != 0 {
		t.Fatalf("flags %+v; want no proofs_missing", got)
	}
}

// A prover that ended for revision 2 and has run again for it once with
// proofs owed (ranOwed) ended for good: the plan asks about the five
// proofs it left out.
func TestAProverThatEndedForGoodRaisesProofsMissing(t *testing.T) {
	g := stagedProofPlan(t, 300, 280, "done", 2)
	g.lineOf(cardID, g.at(290), "prover_again", map[string]any{"prover": "t-prover", "revision": 2, "commit": "abc", "owed": true})
	want := []carddigest.DigestFlag{{Name: "proofs_missing", Detail: "5 of 9 wanted proofs without a store"}}
	if got := proofsMissing(g.digest()); !slices.Equal(got, want) {
		t.Fatalf("flags %+v; want %+v", got, want)
	}
}

// Stage two names no foundation card, so its prover is due from feat2's
// filing, stage one's base1 five hours ago aside. While the prover runs
// for revision 2, 20 minutes after that filing nothing flags, and 200
// minutes after it the flag counts 3 hours.
func TestAProverDueForMoreThanAnHourRaisesProofsMissing(t *testing.T) {
	g := stagedProofPlan(t, 300, 280, "running", 2)
	if got := proofsMissing(g.digest()); len(got) != 0 {
		t.Fatalf("flags 20 minutes after the filing %+v; want no proofs_missing", got)
	}
	g = stagedProofPlan(t, 300, 100, "running", 2)
	want := []carddigest.DigestFlag{{Name: "proofs_missing", Detail: "3 hours"}}
	if got := proofsMissing(g.digest()); !slices.Equal(got, want) {
		t.Fatalf("flags 200 minutes after the filing %+v; want %+v", got, want)
	}
}

// A plan's prover is a step of the plan card's life with no timeline line
// and no event: card_step on it shows its digest line, the plan card
// itself filed at minute 0 step 1 of 2 and the prover filed at minute 1 step 2.
func TestCardStepShowsAPlansProverStep(t *testing.T) {
	g := stagedProofPlan(t, 300, -1, "done", 2)
	got, err := g.r.CardStep(t.Context(), cardID, 2, "card_facts", nil)
	if err != nil {
		t.Fatalf("CardStep: %v", err)
	}
	if want := fmt.Sprintf("#1410 step 2 of 2 at %s\n", g.at(1).Format("2006-01-02 15:04:05 UTC")); !strings.HasPrefix(got, want) || !strings.Contains(got, "prover") {
		t.Fatalf("step 2:\n%s\nwant it to open with %q and name the prover", got, want)
	}
}
