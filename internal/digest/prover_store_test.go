package digest_test

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestAProofTheRunAtMainFlaggedFlags(t *testing.T) {
	t.Run("two flagged", func(t *testing.T) {
		g := proofPlanWorld(t, 40, proofProverPlan())
		g.event(30, factoryd.EventProofsStored, factoryd.FactoryDecider, proofDetail(t, `{"prover": "t-prove", "commit": "m0", "stored": ["size_bound", "door", "reads_calm", "holdout-4"],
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
		g.event(30, factoryd.EventProofsStored, factoryd.FactoryDecider, proofDetail(t, `{"prover": "t-prove", "commit": "m0", "stored": ["size_bound"], "flagged": []}`))
		if d := g.digest(); len(d.Flags) != 0 || len(d.Steps) != 2 || d.Steps[1].Outcome != "1 stored" {
			t.Fatalf("Flags = %v, step 2 %+v, want none and 1 stored", d.Flags, d.Steps[1])
		}
	})
}

// A proofs event whose detail does not decode is a step that says so, its filing's number kept, and its
// detail a line that says so too.
func TestAnUnreadableProofsEventIsAStepThatSaysSo(t *testing.T) {
	g := proofPlanWorld(t, 60, proofProverPlan())
	g.event(30, factoryd.EventProofsFiled, factoryd.FactoryDecider, map[string]any{"prover": "t-prove", "filing": 2, "proofs": "not a list"})
	g.event(40, factoryd.EventProofsStored, factoryd.FactoryDecider, map[string]any{"prover": "t-prove", "stored": 4})
	d := g.digest()
	if len(d.Steps) != 3 {
		t.Fatalf("Steps = %+v, want filed and the two proofs steps", d.Steps)
	}
	for i, want := range []string{"filing 2: unreadable detail", "unreadable detail"} {
		if got := d.Steps[i+1].Outcome; got != want {
			t.Fatalf("step %d outcome = %q, want %q", i+2, got, want)
		}
	}
	for n := 2; n <= 3; n++ {
		if got := g.proofStep(n); !strings.Contains(got, "\nunreadable detail\n") {
			t.Fatalf("CardStep(%d) = %q; want the detail named unreadable", n, got)
		}
	}
}

// A report session records no attempt: the prover's reads by its role and its model; a session without a
// role keeps the attempt.
func TestTheProversSessionIsNamedByItsRole(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		role       map[string]any
	}{
		{"the prover", "prover big", map[string]any{"role": "prover"}},
		{"a session without a role", "0 big", map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := bareDigest(t, 10)
			g.task(kernel.Task{ID: "t-plan", Kind: "agent", Repository: "sf/app", IssueNumber: 1340, Status: "done", Track: "plan", CreatedAt: g.start})
			g.card(func(c *kernel.Task) { c.Source, c.Parent, c.IssueNumber = factoryd.SourceProver, "t-plan", 0 })
			line := func(detail map[string]any) map[string]any { maps.Copy(detail, tc.role); return detail }
			g.line(1, "session_start", line(map[string]any{"session": "s-p", "model": "factory/big", "mode": "report"}))
			g.line(5, "session_end", line(map[string]any{"session": "s-p", "model": "factory/big", "mode": "report", "outcome": "reported",
				"summary": "filed 4 proofs, filing 1", "started": g.at(1).Format(time.RFC3339)}))
			d := g.digest()
			if len(d.Steps) != 2 {
				t.Fatalf("Steps = %+v, want filed and the session", d.Steps)
			}
			if s := d.Steps[1]; s.Kind != "session" || s.Actor != tc.want || s.Outcome != "reported" {
				t.Fatalf("step 2 = %+v, want session %s, reported", s, tc.want)
			}
			if w := "session " + tc.want + " "; !strings.Contains(d.Render(), w) {
				t.Fatalf("Render =\n%s\nwant it to hold %q", d.Render(), w)
			}
		})
	}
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
