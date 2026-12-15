package digest_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestAProofTheRunAtMainFlaggedFlags(t *testing.T) {
	t.Run("two flagged", func(t *testing.T) {
		g := proofPlanWorld(t, 40, proofProverPlan())
		g.event(30, kernel.EventProofsStored, kernel.FactoryDecider, proofDetail(t, `{"prover": "t-prove", "commit": "m0", "stored": ["size_bound", "door", "reads_calm", "holdout-4"],
			"flagged": [{"criterion": "door", "flag": "unrunnable"}, {"criterion": "holdout-4", "flag": "unrunnable"}]}`))
		d := g.digest()
		if len(d.Steps) != 2 {
			t.Fatalf("Steps = %+v, want filed and the store", d.Steps)
		}
		if want := []factoryd.DigestFlag{proofFlag("prover_refused_thrice", "door"), proofFlag("prover_refused_thrice", "holdout-4")}; !slices.Equal(d.Flags, want) {
			t.Fatalf("Flags = %v, want %v", d.Flags, want)
		}
		if got, want := d.Steps[1].Outcome, "4 stored, 2 flagged unrunnable"; got != want {
			t.Fatalf("step 2 outcome = %q, want %q", got, want)
		}
	})
	t.Run("a store with no flag", func(t *testing.T) {
		g := proofPlanWorld(t, 40, proofProverPlan())
		g.event(30, kernel.EventProofsStored, kernel.FactoryDecider, proofDetail(t, `{"prover": "t-prove", "commit": "m0", "stored": ["size_bound"], "flagged": []}`))
		if d := g.digest(); len(d.Flags) != 0 || len(d.Steps) != 2 || d.Steps[1].Outcome != "1 stored" {
			t.Fatalf("Flags = %v, step 2 %+v, want none and 1 stored", d.Flags, d.Steps[1])
		}
	})
}

// The policy's default bound is three sessions in a row without a push: two do not flag, three flag at the
// run's first.
func TestSessionNoPushReadsThePolicyBound(t *testing.T) {
	g := newDigest(t, 40, nil)
	g.session(5, 10, 1, "no_push")
	g.session(15, 20, 2, "no_push")
	g.spend(g.at(6), 0.05)
	g.spend(g.at(16), 0.05)
	if got := g.digest().Flags; len(got) != 0 {
		t.Fatalf("Flags after two sessions without a push = %v, want none", got)
	}
	g.session(25, 30, 3, "no_push")
	g.spend(g.at(26), 0.05)
	if got, want := g.digest().Flags, []factoryd.DigestFlag{proofFlag("session_no_push", "session 1")}; !slices.Equal(got, want) {
		t.Fatalf("Flags after three = %v, want %v", got, want)
	}
}
