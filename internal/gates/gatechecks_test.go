package gates_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g4NewBound is g4New under a policy whose checks bound is nearly past.
func g4NewBound(t *testing.T) *g4Rig {
	return g4NewIn(t, func(tree *policy.Tree) { tree.Document.Waits.Checks = 10 * time.Millisecond })
}

// An invariant's checks still running record one pending outcome; a later
// pass within the checks bound reads the head's checks alone: still pending,
// it records nothing, starts no gate run, and no ask opens.
func TestTheGateWaitsOnPendingChecksWithinTheBound(t *testing.T) {
	g := g4New(t)
	g.base("done", true)
	g.checks("pending")
	g.settle(1)
	if got := g.ran(); !slices.Equal(got, []string{"pending#1"}) {
		t.Fatalf("first pass: outcomes %v; want one gate run and one pending record", got)
	}
	g.settle(2)
	if got := g.ran(); !slices.Equal(got, []string{"pending#1"}) || len(g.pending()) != 0 || g.closed() != 0 {
		t.Fatalf("second pass: outcomes %v, pending %+v, closes %d; want no gate run, no record, no ask", got, g.pending(), g.closed())
	}
}

// Once the checks conclude, the next pass runs the gate: its rows land and
// ran is recorded on the same attempt, and the plan closes with no ask.
func TestTheGateRunsOnceThePendingChecksConclude(t *testing.T) {
	g := g4New(t)
	g.base("done", true)
	g.checks("pending")
	g.settle(1)
	g.checks("success")
	g.settle(2)
	if got := g.ran(); !slices.Equal(got, []string{"pending#1", "ran#1"}) || g.closed() != 1 || len(g.pending()) != 0 {
		t.Fatalf("outcomes %v, closes %d, pending %+v; want ran on attempt 1 and the plan closed", got, g.closed(), g.pending())
	}
}

// Past the checks bound from the pending record, the gate runs once more;
// checks still running end it as ran, with the reason, and the criteria_rerun
// ask opens for the criteria with no row.
func TestPendingChecksPastTheirBoundEndTheRunAsRan(t *testing.T) {
	g := g4NewBound(t)
	g.base("done", true)
	g.checks("pending")
	g.settle(1)
	g.settle(1)
	if got := g.ran(); !slices.Equal(got, []string{"pending#1", "ran#1"}) {
		t.Fatalf("outcomes %v; want the gate run once more and ran on attempt 1", got)
	}
	reason, _ := g.gateRuns()[len(g.gateRuns())-1]["reason"].(string)
	if !strings.Contains(reason, "still running") {
		t.Fatalf("the ran record's reason = %q", reason)
	}
	p := g.pending()
	if len(p) != 1 || p[0].Kind != factoryd.ApprovalCriteriaRerun || !strings.HasPrefix(p[0].Reason, "criteria never judged: the criteria gate has not settled c1, c3. The required checks were still running") {
		t.Fatalf("pending asks = %+v, want the one criteria_rerun ask naming the checks", p)
	}
	g.settle(1)
	if got := g.ran(); !slices.Equal(got, []string{"pending#1", "ran#1"}) {
		t.Errorf("outcomes %v after the ask; want the gate left alone", got)
	}
}

// A restart leaves the started record newest; the pending bound still counts
// from the first pending record, so a run past it ends as ran.
