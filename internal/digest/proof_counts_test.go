package digest_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The head counts the due proofs whose row is stored or opened against all the prover owes: a row the
// newest revision dropped, or a dropped hold-out, is no proof owed.
func TestTheHeadCountsThePlansProofs(t *testing.T) {
	dropped := proofKeyLog()
	dropped.Idx, dropped.ID, dropped.State = 5, "slow_door", factoryd.ProofDropped
	rows := []factoryd.PlanProof{proofProofRow(1, "size_bound", factoryd.ProofStored), proofProofRow(2, "door", factoryd.ProofFiled), proofKeyLog(),
		proofProofRow(6, "old_bound", factoryd.ProofStored), dropped}
	opened := slices.Clone(rows)
	opened[1].State = factoryd.ProofOpened
	// a stored hold-out the criterion reads_calm shadows is holdout-7's proof, not the criterion's
	shadowed := proofStoredKeyLog()
	shadowed.Idx, shadowed.ID = 7, "reads_calm"
	for _, tc := range []struct {
		name           string
		rows           []factoryd.PlanProof
		stored, wanted int
	}{
		{"a filed door, a dropped row and a dropped hold-out", rows, 1, 4},
		{"the door opened", opened, 2, 4},
		{"a shadowed hold-out stored", append(slices.Clone(opened), shadowed), 3, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := proofPlanWorld(t, 0, proofProverPlan(), tc.rows...).digest()
			if d.Head.ProofsStored != tc.stored || d.Head.ProofsWanted != tc.wanted {
				t.Fatalf("Head = %+v, want proofs %d of %d", d.Head, tc.stored, tc.wanted)
			}
			if head, _, _ := strings.Cut(d.Render(), "\n"); tc.stored == 1 {
				if want := "#1410 · plan #1410 size-doors · proofs 1 of 4 stored · budget 5.00 spent 0.00 holds 0.00 EUR · done"; head != want {
					t.Fatalf("head line = %q, want %q", head, want)
				}
			}
		})
	}
	t.Run("a card off the plan track", func(t *testing.T) {
		g := newDigest(t, 0, nil)
		if _, err := g.pg.PutPlanProofs(t.Context(), cardID, 1, opened); err != nil {
			t.Fatal(err)
		}
		off := g.digest()
		if head, _, _ := strings.Cut(off.Render(), "\n"); off.Head.ProofsWanted != 0 || strings.Contains(head, "proofs") {
			t.Fatalf("Head = %+v, head line %q, want no proofs", off.Head, head)
		}
	})
}

// A plan's proofs are missing an hour after its prover is due while no row is stored, counted from its
// foundation card's end or its first card's filing. Once rows are stored, the flag counts the proofs
// still owed. The clock is the real one, a few seconds past its minute: an hour exactly is not reachable.
func TestAMissingProofFlagsAnHourAfterTheProverIsDue(t *testing.T) {
	foundation := func(status, merge string) func(g *digestWorld) {
		return func(g *digestWorld) {
			g.task(kernel.Task{ID: "t1411", Kind: "agent", Repository: "sf/app", IssueNumber: 1411, Source: factoryd.SourcePlan, Parent: cardID,
				PlanKey: "foundation", Status: status, MergeCommit: merge, CreatedAt: g.at(0)})
		}
	}
	filed := func(m int) func(g *digestWorld) {
		return func(g *digestWorld) {
			g.task(kernel.Task{ID: "t1412", Kind: "agent", Repository: "sf/app", IssueNumber: 1412, Source: factoryd.SourcePlan, Parent: cardID,
				PlanKey: "sizes", Status: "queued", CreatedAt: g.at(m)})
		}
	}
	stored := func(holdout factoryd.PlanProof) func(g *digestWorld) {
		return func(g *digestWorld) {
			if _, err := g.pg.PutPlanProofs(t.Context(), cardID, 1, []factoryd.PlanProof{proofProofRow(1, "size_bound", factoryd.ProofStored),
				proofProofRow(2, "door", factoryd.ProofStored), proofProofRow(3, "reads_calm", factoryd.ProofStored), holdout}); err != nil {
				t.Fatal(err)
			}
		}
	}
	noFoundation := proofProverPlan()
	noFoundation.Cards = noFoundation.Cards[1:]
	invariants := proofProverPlan()
	invariants.Criteria = invariants.Criteria[3:]
	done := foundation("done", "abc")
	for _, tc := range []struct {
		name string
		plan factoryd.Plan
		at   int
		seed []func(g *digestWorld)
		want []factoryd.DigestFlag
	}{
		{"an hour and a minute after the merge", proofProverPlan(), 61, []func(*digestWorld){done}, []factoryd.DigestFlag{proofFlag("proofs_missing", "1 hour")}},
		{"three hours and a minute after", proofProverPlan(), 181, []func(*digestWorld){done}, []factoryd.DigestFlag{proofFlag("proofs_missing", "3 hours")}},
		{"under an hour after", proofProverPlan(), 59, []func(*digestWorld){done}, nil},
		{"a foundation done without a merge", proofProverPlan(), 61, []func(*digestWorld){foundation("done", "")}, []factoryd.DigestFlag{proofFlag("proofs_missing", "1 hour")}},
		{"every proof stored", proofProverPlan(), 181, []func(*digestWorld){done, stored(proofStoredKeyLog())}, nil},
		{"3 of 4 stored", proofProverPlan(), 181, []func(*digestWorld){done, stored(proofKeyLog())},
			[]factoryd.DigestFlag{proofFlag("proofs_missing", "1 of 4 wanted proofs without a store")}},
		{"the store's event with no row stored", proofProverPlan(), 181, []func(*digestWorld){done, func(g *digestWorld) {
			g.event(30, factoryd.EventProofsStored, factoryd.FactoryDecider, map[string]any{"prover": "t-prove", "commit": "m0", "stored": []any{"size_bound"}, "flagged": []any{}})
		}}, []factoryd.DigestFlag{proofFlag("proofs_missing", "3 hours")}},
		{"a foundation not done", proofProverPlan(), 181, []func(*digestWorld){foundation("in-review", "")}, nil},
		{"a plan with no foundation card, its first card filed 61 minutes ago", noFoundation, 181, []func(*digestWorld){filed(120)},
			[]factoryd.DigestFlag{proofFlag("proofs_missing", "1 hour")}},
		{"a plan with no foundation card, its first card filed 59 minutes ago", noFoundation, 181, []func(*digestWorld){filed(122)}, nil},
		{"a plan with no foundation card and no card filed", noFoundation, 181, nil, nil},
		{"a plan that owes no proof", invariants, 181, []func(*digestWorld){done}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := proofPlanWorld(t, tc.at, tc.plan)
			for _, seed := range tc.seed {
				seed(g)
			}
			if got := g.digest().Flags; !slices.Equal(got, tc.want) {
				t.Fatalf("Flags = %v, want %v", got, tc.want)
			}
		})
	}
}
