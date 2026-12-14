package digest_test

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestTheBoardDigestPlanLineCountsTheProofs(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardPlan("session-metrics", boardProverPlan())
	g.boardCard("t1440", 1440, "done", "", 1, boardChild("k1440"))
	stored := factoryd.PlanProof{Idx: 1, Round: 1, ID: "size_bound", Criterion: "size_bound", Origin: factoryd.ProofOriginCriterion, State: factoryd.ProofStored,
		Path: "proofs/size_bound/size_bound_test.go", Suite: "./proofs/size_bound", Name: "TestSizeBound", Code: "package size_bound"}
	keyLog := factoryd.PlanProof{Idx: 4, Round: 1, ID: "key_log", Origin: factoryd.ProofOriginHoldout, Claim: "Every key turn lands in the log",
		Inputs: "three turns of key 7", Expected: "three log rows", State: factoryd.ProofOkayed}
	if _, err := g.pg.PutPlanProofs(t.Context(), "t1344", 1, []factoryd.PlanProof{stored, keyLog}); err != nil {
		t.Fatal(err)
	}
	b := g.boardDigestOf()
	if len(b.Plans) != 1 || b.Plans[0].ProofsStored != 1 || b.Plans[0].ProofsWanted != 4 {
		t.Fatalf("Plans = %+v, want one plan with proofs 1 of 4", b.Plans)
	}
	if want := "\nplans:\n#1344 session-metrics  done 1 · proofs 1 of 4 stored\ncaps:\n"; !strings.Contains(b.Render(), want) {
		t.Fatalf("Render =\n%s\nwant it to hold\n%s", b.Render(), want)
	}
}

// A plan's line names its live prover, a step of the plan and no card of
// the digest: a done plan whose prover runs stands on no card line.
func TestTheBoardDigestPlanLineNamesItsLiveProver(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardPlan("session-metrics", boardProverPlan())
	g.boardCard("t1440", 1440, "done", "", 1, boardChild("k1440"))
	g.boardCard("t-prove", 0, "running", "session", 3, func(t *kernel.Task) { t.Source, t.Parent = factoryd.SourceProver, "t1344" })
	b := g.boardDigestOf()
	if len(b.Cards) != 0 {
		t.Errorf("Cards = %+v, want none: the prover is a step of its plan", b.Cards)
	}
	if want := "\nplans:\n#1344 session-metrics  done 1 · proofs 0 of 3 stored · prover running, session\ncaps:\n"; !strings.Contains(b.Render(), want) {
		t.Fatalf("Render =\n%s\nwant it to hold\n%s", b.Render(), want)
	}
}

// A prover that is done is no live prover: the plan's line names none.
func TestTheBoardDigestPlanLineNamesNoFinishedProver(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardPlan("session-metrics", boardProverPlan())
	g.boardCard("t-prove", 0, "done", "", 3, func(t *kernel.Task) { t.Source, t.Parent = factoryd.SourceProver, "t1344" })
	if want := "\nplans:\n#1344 session-metrics  no cards · proofs 0 of 3 stored\ncaps:\n"; !strings.Contains(g.boardDigestOf().Render(), want) {
		t.Fatalf("Render =\n%s\nwant it to hold\n%s", g.boardDigestOf().Render(), want)
	}
}

// A plan's card counts read each key's card: a card that failed into a
// running successor counts as the successor, running.
func TestTheBoardDigestCountsEachKeysCard(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardPlan("session-metrics", factoryd.Plan{})
	g.boardCard("t1440", 1440, "done", "", 1, boardChild("k1440"))
	g.boardCard("t1451", 1451, "failed", "", 2, boardChild("k1451"))
	g.boardCard(factoryd.SuccessorID("t1451"), 1460, "running", factoryd.GateSession, 3, func(t *kernel.Task) { boardChild("k1451")(t); t.Source = factoryd.SourceSuccessor })
	plans := g.boardDigestOf().Plans
	if want := map[string]int{"done": 1, "running": 1}; len(plans) != 1 || !maps.Equal(plans[0].Children, want) {
		t.Fatalf("plans %+v, want one whose cards count %v", plans, want)
	}
}

// A plan whose revision does not decode is one line that says so, and the
// digest goes on, as it does past a card it cannot read. A store read
// that fails is the digest's error.
func TestTheBoardDigestNamesAnUnreadablePlan(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardPlan("session-metrics", boardProverPlan())
	g.boardPlanCard("t1345", 1345, "door-keys", 1)
	if _, err := g.pg.AddPlanRevision(t.Context(), "t1345", json.RawMessage(`{"criteria": 5}`), "r2"); err != nil {
		t.Fatal(err)
	}
	b := g.boardDigestOf()
	if want := "\nplans:\n#1344 session-metrics  no cards · proofs 0 of 3 stored\n#1345 door-keys  unreadable\ncaps:\n"; !strings.Contains(b.Render(), want) {
		t.Fatalf("Render =\n%s\nwant it to hold\n%s", b.Render(), want)
	}
	exec(t, g.pg, `ALTER TABLE plan_proofs RENAME TO plan_proofs_gone`)
	t.Cleanup(func() {
		g.pg.DB().ExecContext(context.Background(), `ALTER TABLE plan_proofs_gone RENAME TO plan_proofs`)
	})
	if _, err := g.r.BoardDigest(t.Context(), "sf/app"); err == nil || !strings.Contains(err.Error(), "plan_proofs") {
		t.Fatalf("BoardDigest with the proofs unread = %v, want the read's error", err)
	}
}
