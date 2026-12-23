package taskflow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// Three sessions in a row with no model answer take no number of the
// session cap and ask a human, naming the last stop; an answered session
// starts the row again.
func TestThreeSessionsWithNoModelAnswerAskAHuman(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionUnanswered = true
		h.sessionResults = []activityio.SessionResult{
			{Outcome: activityio.OutcomeNoPush, SessionID: "s1", Summary: "the gateway refused"},
			{Outcome: activityio.OutcomeNoPush, SessionID: "s2", Summary: "the gateway refused"},
			{Outcome: activityio.OutcomeNoPush, SessionID: "s3", Summary: "the gateway refused"},
			pushed("s4", "c1"),
		}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	h.answerCaseAfter(30*time.Minute, 701)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 4 {
		t.Fatalf("sessions = %d, want the three unanswered and one after the ask", len(h.sessions))
	}
	// the unanswered sessions took no number of the session cap
	if h.sessions[3].Attempt != 1 {
		t.Fatalf("attempt after the ask = %d, want 1: the unanswered ran to no number", h.sessions[3].Attempt)
	}
	if len(h.asks) != 1 || !strings.Contains(h.asks[0], "No session got a model answer") {
		t.Fatalf("asks = %v, want the no-answer ask once", h.asks)
	}
	if k := h.tripInputs[0].Kind; k != casekinds.CaseNoAnswer {
		t.Fatalf("ask kind = %q, want no_answer", k)
	}
}

// Returns from one stage keep the model up to limits.stronger_after, and the
// next return takes the stronger rung; returns on another trip do not count
// toward it.
func TestReturnsPastStrongerAfterTakeTheStrongerRung(t *testing.T) {
	for _, c := range []struct {
		second string
		want   string
	}{
		{"repetition", "factory/big"},
		{"no_progress", "factory/small"},
	} {
		h := newRig(t, func(h *rig) {
			h.sessionResults = []activityio.SessionResult{
				{Outcome: activityio.OutcomeRedirect, SessionID: "s1", Trip: "repetition", Findings: []string{"a"}},
				{Outcome: activityio.OutcomeRedirect, SessionID: "s2", Trip: c.second, Findings: []string{"b"}},
				pushed("s3", "c1"),
			}
		})
		h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
		if final := h.run(); final != "done" {
			t.Fatalf("second trip %s: final = %q; want done", c.second, final)
		}
		var models []string
		for _, in := range h.sessions {
			models = append(models, in.Model)
		}
		if want := []string{"factory/small", "factory/small", c.want}; !slices.Equal(models, want) {
			t.Fatalf("second trip %s: models = %v, want %v (stronger_after %d)", c.second, models, want, rigConfig().StrongerAfter)
		}
	}
}

// A session that ended on the cut_before_tool trip's retry_stronger hands
// the card to the stronger rung at once: the next session runs on big.
func TestACutBeforeAnyToolCallRunsTheNextSessionOnBig(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.sessionResults = []activityio.SessionResult{
			{Outcome: activityio.OutcomeRetryStronger, SessionID: "s1", Trip: "cut_before_tool"},
			pushed("s2", "c1"),
		}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	var models []string
	for _, in := range h.sessions {
		models = append(models, in.Model)
	}
	if want := []string{"factory/small", "factory/big"}; !slices.Equal(models, want) {
		t.Fatalf("models = %v, want %v", models, want)
	}
}

// The session cap's card asks once and lists each finding once, and the
// answer buys one more session.
func TestTheSessionCapCardListsEachFindingOnceAndAsksOnce(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.MaxSessions = 2
		h.checksResults = []activityio.ChecksResult{
			{State: activityio.ChecksFailure, Findings: []string{"the login test fails"}},
			{State: activityio.ChecksFailure, Findings: []string{"the login test fails"}},
			{State: activityio.ChecksFailure, Findings: []string{"the login test fails"}},
			{State: activityio.ChecksSuccess},
			{State: activityio.ChecksSuccess},
		}
		h.sessionResults = []activityio.SessionResult{
			pushed("s1", "c1"),
			pushed("s2", "c2"),
		}
	})
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	// the console's answer to a cap card extends the card: the raise is on
	// the row, which ReadUsage reads back. Each answer buys one session.
	h.answerCaseAfter(30*time.Minute, 701)
	h.env.RegisterDelayedCallback(func() { h.usageRow.RaisedSessions = 1 }, 30*time.Minute)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.asks) != 1 {
		t.Fatalf("asks = %d, want the cap card once", len(h.asks))
	}
	ask := h.asks[0]
	// the card names the finding once per round line and adds no bare copy
	// of it: two red rounds, two lines, no repetition beside them
	if n := strings.Count(ask, "the login test fails"); n != 2 {
		t.Fatalf("the cap card names the finding %d times, want once per red round: %q", n, ask)
	}
	if strings.Count(ask, "- checks, round 1: the login test fails") != 1 ||
		strings.Count(ask, "- checks, round 2: the login test fails") != 1 ||
		strings.Contains(ask, "\n- the login test fails") {
		t.Fatalf("the cap card's lines are not one per round: %q", ask)
	}
	// the run's own grant buys one session past the cap, the answer's
	// raise the rest: with the raise the sessions run on
	if len(h.sessions) != 3 {
		t.Fatalf("sessions = %d, want the sessions the grant and the answer bought", len(h.sessions))
	}
}

// A writer's comment on a card at its session cap gives no room: the ask
// stands, so the cap asks once, and the comment waits as an answer for
// the session the room buys.
func TestACommentAtTheSessionCapLeavesTheAskStanding(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.MaxSessions = 2
		h.checksResults = []activityio.ChecksResult{
			{State: activityio.ChecksFailure, Findings: []string{"the login test fails"}},
			{State: activityio.ChecksFailure, Findings: []string{"the login test fails"}},
			{State: activityio.ChecksFailure, Findings: []string{"the login test fails"}},
			{State: activityio.ChecksSuccess},
			{State: activityio.ChecksSuccess},
		}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	h.signalAfter(10*time.Minute, stepnames.SignalHumanComment, activityio.TaskSignal{Author: "sebastian", Comment: 99001, Body: "Mock the clock in the login test."})
	h.answerCaseAfter(30*time.Minute, 701)
	h.env.RegisterDelayedCallback(func() { h.usageRow.RaisedSessions = 1 }, 30*time.Minute)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.asks) != 1 {
		t.Fatalf("asks = %d, want the cap card once: %q", len(h.asks), h.asks)
	}
	if len(h.sessions) != 3 || !slices.ContainsFunc(h.sessions[2].Answers, func(a string) bool { return strings.Contains(a, "Mock the clock in the login test.") }) {
		t.Fatalf("sessions = %d, the last one's answers %q; want three, the comment among the last one's answers", len(h.sessions), h.sessions[len(h.sessions)-1].Answers)
	}
}
