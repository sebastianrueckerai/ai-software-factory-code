package ladder_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Every failed check-in kind names its cause on the trip: the stop rides on
// the case's problem, the face says what a reply does, and no rung answers
// the ask.
func TestTheCheckinStopsNameTheirCauseOnTheTrip(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.repo()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the check-in failed", "work")
	w.task("t-check", "waiting-agent", func(c *kernel.Task) { c.IssueNumber = issue.Number; c.BudgetEUR = 5 })
	cases := []struct {
		kind   factoryd.CaseKind
		reason string
	}{
		{factoryd.CaseCheckinFailed, "the check-in ended unreadable: the answers were refused twice"},
		{factoryd.CaseCheckinShare, factoryd.CheckinStopCallCap + ": the check-in's calls are spent"},
	}
	for _, tc := range cases {
		out := w.trip(factoryd.TripInput{TaskID: "t-check", Reason: tc.reason, Kind: tc.kind})
		if out.Rung != 2 {
			t.Fatalf("%s's trip = %+v, want the case handed to rung 2", tc.kind, out)
		}
		out = w.rung2Up("t-check", out)
		c := w.caseByID(out.CaseID)
		if c.Status != factoryd.CaseAtHuman {
			t.Fatalf("%s's case is %s, want it at the human", tc.kind, c.Status)
		}
		next := factoryd.TripNext(c)
		if !strings.Contains(next, "Reply on this issue") {
			t.Fatalf("%s's face says %q, want what a reply starts", tc.kind, next)
		}
	}
}

// A failed check-in's face says what a reply does per kind: the failed
// check-in's reply starts no attempt while the card cannot fund one, and
// the spend stops' faces name their own cap.
func TestTheCheckinFacesMatchWhatAReplyDoes(t *testing.T) {
	w := newWorld(t)
	w.repo()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the check-in failed", "work")
	w.task("t-face", "waiting-agent", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	spent := factoryd.Case{Kind: factoryd.CaseCheckinFailed, Facts: map[string]any{"attempts": 1, "session_cap": 3, "agent_time_s": 1800, "agent_time_cap_s": 1800, "session_least_s": 300}}
	if said := factoryd.TripNext(spent); !strings.Contains(said, "A reply alone starts no attempt") ||
		!strings.Contains(said, "asks the agent-time cap next") {
		t.Fatalf("the spent check-in's face says %q, want what a reply does named", said)
	}
	limited := factoryd.Case{Kind: factoryd.CaseCheckinFailed, Facts: map[string]any{"attempts": 1, "session_cap": 1, "agent_time_s": 600, "agent_time_cap_s": 3600, "session_least_s": 300}}
	if said := factoryd.TripNext(limited); !strings.Contains(said, "asks the session cap next") {
		t.Fatalf("the limited check-in's face says %q, want the session cap named", said)
	}
	unread := factoryd.Case{Kind: factoryd.CaseCheckinShare, Facts: map[string]any{"attempts": 1}}
	if said := factoryd.TripNext(unread); !strings.Contains(said, "limits could not be read") {
		t.Fatalf("the unread limits' face says %q, want the read named", said)
	}
}
