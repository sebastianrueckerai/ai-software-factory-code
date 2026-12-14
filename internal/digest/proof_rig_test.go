package digest_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// proofPointer names a session's transcript read by the session and its n.
func proofPointer(session string, n int) string { return fmt.Sprintf("read %s n %d", session, n) }

// proofDetail is an event's detail as its row reads back: s decoded.
func proofDetail(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("detail %s: %v", s, err)
	}
	return m
}

func proofFlag(name, detail string) factoryd.DigestFlag {
	return factoryd.DigestFlag{Name: name, Detail: detail}
}

// proofPlan has the criteria of the plan whose blind proofs the digest shows: four test criteria,
// an invariant, a judgement and the human criterion pages_ok.
func proofPlan() factoryd.Plan {
	return factoryd.Plan{
		Criteria: []factoryd.PlanCriterion{
			{ID: "size_bound", Kind: factoryd.CriterionTest, Claim: "A size over the bound is refused", Inputs: "POST /api/sizes with 3.75 against a bound of 3.5",
				Expected: "400 and no row in the store"},
			{ID: "group_open", Kind: factoryd.CriterionTest, Claim: "A group opens at its hours", Inputs: "GET /groups/7 at 09:00", Expected: "200 and open true"},
			{ID: "door", Kind: factoryd.CriterionTest, Claim: "A door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200"},
			{ID: "no_proof", Kind: factoryd.CriterionTest, Claim: "c", Inputs: "i", Expected: "e"},
			{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."},
			{ID: "judged", Kind: factoryd.CriterionJudgement, Claim: "j", Inputs: "i", Prompt: "p"},
			{ID: "pages_ok", Kind: factoryd.CriterionHuman, Claim: "The help page names every panel", Inputs: "the help page", Expected: "every panel"},
		},
		Cards: []factoryd.PlanCard{{Key: "integ", Role: factoryd.RoleIntegration, Title: "integrate", Brief: "b"},
			{Key: "sizes", Role: factoryd.RoleFeature, Title: "sizes", Brief: "b"}},
	}
}

// proofProverPlan is the plan whose prover files proofs: three criteria that want a proof, an invariant.
func proofProverPlan() factoryd.Plan {
	return factoryd.Plan{
		Spec:    &factoryd.Spec{Outcome: "Sizes over the bound are refused, and every key turn is logged.", Glossary: []string{"bound: the largest size a request may name"}},
		Summary: "s",
		Criteria: []factoryd.PlanCriterion{
			{ID: "size_bound", Kind: factoryd.CriterionTest, Claim: "A size over the bound is refused", Inputs: "POST /api/sizes with 3.75 against a bound of 3.5",
				Expected: "400 and no row in the store"},
			{ID: "door", Kind: factoryd.CriterionTest, Claim: "A door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200"},
			{ID: "reads_calm", Kind: factoryd.CriterionJudgement, Claim: "The sizes page reads calm", Inputs: "the sizes page with three sizes",
				Prompt: "Does the page read calm? Answer met or unmet."},
			{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."},
		},
		Cards: []factoryd.PlanCard{
			{Key: "foundation", Role: factoryd.RoleFoundation, Title: "t",
				Brief: "Lay out internal/server.New, the Store interface in internal/store and the user a handler reads from auth.User."},
			{Key: "sizes", Role: factoryd.RoleFeature, Title: "t", Brief: "b"},
			{Key: "integration", Role: factoryd.RoleIntegration, Title: "t", Brief: "b"},
		},
	}
}

// proofProofRow is a criterion's row of state, its test's code beside it.
func proofProofRow(idx int, id, state string) factoryd.PlanProof {
	return factoryd.PlanProof{Idx: idx, Round: 1, ID: id, Criterion: id, Origin: factoryd.ProofOriginCriterion, State: state, Path: "proofs/" + id + "/" + id + "_test.go",
		Suite: "./proofs/" + id, Name: "Test_" + id, Code: "package " + id}
}

// proofKeyLog is the plan's okayed hold-out.
func proofKeyLog() factoryd.PlanProof {
	return factoryd.PlanProof{Idx: 4, Round: 1, ID: "key_log", Origin: factoryd.ProofOriginHoldout, Claim: "Every key turn lands in the log",
		Inputs: "three turns of key 7", Expected: "three log rows", State: factoryd.ProofOkayed}
}

// proofStoredKeyLog is proofKeyLog stored with its test.
func proofStoredKeyLog() factoryd.PlanProof {
	h := proofKeyLog()
	h.State, h.Path, h.Suite, h.Name, h.Code = factoryd.ProofStored, "proofs/key_log/key_log_test.go", "./proofs/key_log", "TestKeyLog", "package key_log"
	return h
}

// proofPlanWorld is a world whose card t1410 is the plan itself, done, with plan p's revision and the proof rows.
func proofPlanWorld(t *testing.T, now int, p factoryd.Plan, rows ...factoryd.PlanProof) *digestWorld {
	t.Helper()
	g := newDigest(t, now, func(c *kernel.Task) { c.Track, c.Status, c.PlanName = policy.TrackPlan, "done", "size-doors" })
	if err := g.pg.SetPlanName(t.Context(), cardID, "size-doors"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.AddPlanRevision(t.Context(), cardID, mustJSON(p), "r1"); err != nil {
		t.Fatal(err)
	}
	if len(rows) > 0 {
		if _, err := g.pg.PutPlanProofs(t.Context(), cardID, 1, rows); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

// proofKeyCard is a world whose card t1410 is plan1's card under key, plan1 holding proofPlan's revision;
// change edits the card as well.
func proofKeyCard(t *testing.T, now int, key string, change func(*kernel.Task)) *digestWorld {
	t.Helper()
	g := bareDigest(t, now)
	g.task(kernel.Task{ID: "plan1", Repository: "sf/app", IssueNumber: 1340, Kind: "agent", Track: policy.TrackPlan, Status: "done", PlanName: "blind proofs", CreatedAt: g.start})
	if _, err := g.pg.AddPlanRevision(t.Context(), "plan1", mustJSON(proofPlan()), "r1"); err != nil {
		t.Fatal(err)
	}
	g.card(func(c *kernel.Task) {
		c.Source, c.Parent, c.PlanKey = factoryd.SourcePlan, "plan1", key
		if change != nil {
			change(c)
		}
	})
	return g
}

// step reads CardStep n of the card.
func (g *digestWorld) proofStep(n int) string {
	g.t.Helper()
	s, err := g.r.CardStep(g.t.Context(), cardID, n, "card", proofPointer)
	if err != nil {
		g.t.Fatalf("CardStep(%d): %v", n, err)
	}
	return s
}
