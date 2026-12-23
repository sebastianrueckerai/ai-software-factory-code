package taskflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

var (
	approve  = gateresults.Review{Verdict: "approve"}
	concerns = gateresults.Review{Verdict: "concerns", Findings: []string{"the handler drops the error"}}
	unfunded = activityio.Funding{Why: activityio.BudgetRefused + ": Raise the budget and answer, or close the card.\nThe card spent 4.60 EUR of its 5.00 EUR budget"}
)

// A card whose last allowed session pushed takes the push through its
// gates and merges: the session limit is no question when no session is
// to start.
func TestALastSessionsPushMergesWithNoCase(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.MaxSessions = 1
		h.reviewResults = []gateresults.Review{approve}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.asks) != 0 || len(h.sessions) != 1 || len(h.merges) != 1 || h.reviews != 1 {
		t.Fatalf("asks %q, sessions %d, merges %v, reviews %d; want no ask, one session, one merge, one review", h.asks, len(h.sessions), h.merges, h.reviews)
	}
}

// The same card whose review sends it back opens the session cap then,
// and the case names the review's finding the next session is for.
func TestAReviewThatSendsALastSessionBackOpensTheCapWithItsFindings(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.MaxSessions = 1
		h.reviewResults = []gateresults.Review{concerns, approve}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.answerCaseAfter(30*time.Minute, 701)
	h.env.RegisterDelayedCallback(func() { h.usageRow.RaisedSessions = 1 }, 30*time.Minute)
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.tripInputs) != 1 || h.tripInputs[0].Kind != casekinds.CaseSessionCap {
		t.Fatalf("trips %+v; want the session cap once", h.tripInputs)
	}
	if !strings.Contains(h.asks[0], "\n- review, round 1: the handler drops the error") {
		t.Fatalf("the cap's ask %q does not name the review's finding", h.asks[0])
	}
	if len(h.sessions) != 2 || h.reviews != 2 {
		t.Fatalf("sessions %d, reviews %d; want the session the raise bought and its review", len(h.sessions), h.reviews)
	}
}

// A card whose money pays its gates but not another session takes its
// push through the gates: a pass merges with no case and reads no floor
// after the push.
func TestAPushTheMoneyCannotFollowUpStillMerges(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.funding = []activityio.Funding{{}, unfunded}
		h.reviewResults = []gateresults.Review{approve}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.asks) != 0 || h.fundingCalls != 1 || len(h.merges) != 1 {
		t.Fatalf("asks %q, funding reads %d, merges %v; want no ask, the first session's read alone, one merge", h.asks, h.fundingCalls, h.merges)
	}
}

// The same card whose review sends it back opens the budget floor then,
// and the case names the finding the unfunded session would be for.
func TestAReviewThatNeedsAnUnfundedSessionOpensTheFloorWithItsFindings(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.funding = []activityio.Funding{{}, unfunded, {}}
		h.reviewResults = []gateresults.Review{concerns, approve}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.answerCaseAfter(30*time.Minute, 701)
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.tripInputs) != 1 || h.tripInputs[0].Kind != casekinds.CaseBudgetFloor {
		t.Fatalf("trips %+v; want the budget floor once", h.tripInputs)
	}
	if ask := h.asks[0]; !strings.HasPrefix(ask, unfunded.Why) || !strings.HasSuffix(ask, "\n- the handler drops the error") {
		t.Fatalf("the floor's ask %q is not the refusal followed by the review's finding", ask)
	}
	if len(h.sessions) != 2 || h.fundingCalls != 3 {
		t.Fatalf("sessions %d, funding reads %d; want two sessions and three reads", len(h.sessions), h.fundingCalls)
	}
}

// A card at its session cap that never pushed asks the cap before the
// next session, as it always did.
func TestACardAtItsCapWithNoPushOpensTheCap(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.MaxSessions = 1
		h.reviewResults = []gateresults.Review{approve}
		h.sessionResults = []activityio.SessionResult{
			{Outcome: activityio.OutcomeNoPush, SessionID: "s1", Summary: "no push", Findings: []string{"the build is red"}},
			pushed("s2", "c1"),
		}
	})
	h.answerCaseAfter(30*time.Minute, 701)
	h.env.RegisterDelayedCallback(func() { h.usageRow.RaisedSessions = 1 }, 30*time.Minute)
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.tripInputs) != 1 || h.tripInputs[0].Kind != casekinds.CaseSessionCap || len(h.prsOpened) != 1 || h.prsOpened[0] != "c1" {
		t.Fatalf("trips %+v, pull requests opened on %v; want the session cap once, then the one push gated", h.tripInputs, h.prsOpened)
	}
}

// A human's reverify on a pushed head at the session cap takes the head
// through every gate again with no session: a pass merges, and only a gate
// that sends the head back opens the cap once more.
func TestAReverifyAtTheCapRunsTheGatesOnThePushedHead(t *testing.T) {
	for name, c := range map[string]struct {
		reviews []gateresults.Review
		asks    int
	}{
		"the gates pass":           {[]gateresults.Review{concerns, approve}, 1},
		"the review sends it back": {[]gateresults.Review{concerns, concerns, approve}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRig(t, func(h *rig) {
				h.cfg.MaxSessions = 1
				h.reviewResults = c.reviews
			})
			reverify := func(d time.Duration, id int64) {
				h.env.RegisterDelayedCallback(func() {
					h.env.SignalWorkflow(stepnames.SignalCaseResolved, activityio.TaskSignal{Author: "sebastian", At: h.env.Now(),
						Case: &activityio.CaseSignal{CaseID: id, Rung: 3, By: "sebastian", Res: cases.Resolution{Action: cases.ActReverify}}})
				}, d)
			}
			for i := range c.asks {
				reverify(time.Duration(i+1)*30*time.Minute, int64(701+i))
			}
			h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			if final := h.run(); final != "done" {
				t.Fatalf("final = %q; want done", final)
			}
			if len(h.asks) != c.asks || len(h.sessions) != 1 || h.reviews != c.asks+1 || len(h.policies) != c.asks+1 || len(h.checksRead) != c.asks+1 {
				t.Fatalf("asks %d, sessions %d, reviews %d, policy gates %d, checks %d; want %d asks, one session, and every gate once per pass",
					len(h.asks), len(h.sessions), h.reviews, len(h.policies), len(h.checksRead), c.asks)
			}
			for _, in := range h.tripInputs {
				if in.Kind != casekinds.CaseSessionCap {
					t.Fatalf("trip %+v; want only the session cap", in)
				}
			}
		})
	}
}
