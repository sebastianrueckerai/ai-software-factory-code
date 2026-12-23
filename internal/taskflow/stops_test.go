package taskflow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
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

// Card #3108: a human wrote on the card while session 3 ran (comment 56217,
// 12:31) that the review's premise was wrong. No ask stood for it, and the
// next ask's wait dropped it as older than its escalation. Now the comment
// reaches the next session's answers, as a comment on the card.
func TestACommentWrittenWhileASessionRunsReachesTheNextSession(t *testing.T) {
	const words = "The review's premise is wrong. The load test project's models big and small go to the scripted provider (cmd/fake-provider), not to real providers."
	h := newRig(t, func(h *rig) {
		h.reviewResults = []gateresults.Review{
			{Verdict: "concerns", Findings: []string{"Nothing in the diff addresses the card: investigate the upstream 500s of model big and small."}, Commit: "c1"},
			{Verdict: "approve", Commit: "c2"},
		}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
		h.duringSession = map[int]func(){1: func() {
			h.env.SignalWorkflow(stepnames.SignalHumanComment, activityio.TaskSignal{Author: "controller", Comment: 56217, Body: words,
				At: time.Date(2026, 12, 23, 12, 31, 21, 0, time.UTC)})
		}}
	})
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	want := "controller (2026-12-23), on the card: " + words
	if len(h.sessions) != 2 || !slices.Contains(h.sessions[1].Answers, want) {
		t.Fatalf("sessions = %d, the second one's answers %q; want two, the comment among the second one's answers as %q", len(h.sessions), h.sessions[len(h.sessions)-1].Answers, want)
	}
}

// A comment written before the escalation that stands, which no ask took,
// is no answer to that escalation, and still reaches the next session: the
// comment of 12:31 on card #3108 came before the session cap's ask, whose
// wait dropped it as older than its escalation (601 here).
func TestACommentOlderThanTheEscalationReachesTheNextSession(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.MaxSessions = 1
		h.reviewResults = []gateresults.Review{
			{Verdict: "concerns", Findings: []string{"Nothing in the diff addresses the card: investigate the upstream 500s of model big and small."}, Commit: "c1"},
			{Verdict: "approve", Commit: "c2"},
		}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(10*time.Minute, stepnames.SignalHumanComment, activityio.TaskSignal{Author: "controller", Comment: 590, Body: "The fix is right."})
	h.env.RegisterDelayedCallback(func() { h.usageRow.RaisedSessions = 1 }, 30*time.Minute)
	h.answerCaseAfter(30*time.Minute, 701)
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.sessions) != 2 || !slices.Contains(h.sessions[1].Answers, "controller, on the card: The fix is right.") {
		t.Fatalf("sessions = %d, the second one's answers %q; want the comment among them", len(h.sessions), h.sessions[len(h.sessions)-1].Answers)
	}
}

// disputed3108 is round 3's review of card #3108 as the factory now reads
// it: the finding kept against session 3's refutation, whose evidence code
// read from the session's record.
func disputed3108(commit string) gateresults.Review {
	const finding = "cmd/fake-provider/main.go: the change adds fake answers and nothing for the card's fault."
	return gateresults.Review{Verdict: "concerns", Commit: commit, Findings: []string{finding},
		Disputed: []gateresults.DisputedFinding{{ID: "5138a4cefdf2", Text: finding, By: gateresults.ByAgent,
			Refuted:  "The load test project's models go to the scripted provider, whose missing answer made the 500s.",
			Evidence: []string{"record 41: model_alias_target: scripted", "record 87: no canned answer proofs.json"},
			Kept:     "no trace ties the 500s to the fake provider"}}}
}

// A finding the review keeps against a refutation code read goes to a
// human once, as the findings-repeated ask that names the finding, the
// refutation with its evidence and both reasons. The human's overrule
// checks the head again, and the review that follows approves.
func TestAKeptRefutedFindingAsksAHumanOnceAndTheOverruleChecksAgain(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.reviewResults = []gateresults.Review{disputed3108("c1"), {Verdict: "approve", Commit: "c1"}}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1")}
	})
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(stepnames.SignalCaseResolved, activityio.TaskSignal{Author: "controller", At: h.env.Now(),
			Case: &activityio.CaseSignal{CaseID: 701, Rung: 3, By: "controller",
				Res: cases.Resolution{Action: cases.ActReverify, Overrule: true, Note: "The review's premise is wrong."}}})
	}, 30*time.Minute)
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.tripInputs) != 1 || h.tripInputs[0].Kind != casekinds.CaseFindingsRepeated {
		t.Fatalf("trips %+v; want the one findings-repeated ask", h.tripInputs)
	}
	for _, want := range []string{"finding 5138a4cefdf2: cmd/fake-provider/main.go", "refuted by the card's agent: The load test project's models go to the scripted provider",
		"evidence: record 87: no canned answer proofs.json", "the review kept it: no trace ties the 500s to the fake provider"} {
		if !strings.Contains(h.asks[0], want) {
			t.Errorf("the ask lacks %q:\n%s", want, h.asks[0])
		}
	}
	if len(h.sessions) != 1 || h.reviews != 2 {
		t.Fatalf("%d sessions, %d reviews; want the one session and the review again after the overrule", len(h.sessions), h.reviews)
	}
}

// A human asked about a disputed finding once is not asked again: when the
// answer gives the agent another session and the review keeps the same
// finding, it goes back to the agent.
func TestADisputedFindingAsksAHumanOnlyOnce(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.MaxSessions = 3
		h.reviewResults = []gateresults.Review{disputed3108("c1"), disputed3108("c2"), {Verdict: "approve", Commit: "c3"}}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2"), pushed("s3", "c3")}
	})
	h.answerCaseAfter(30*time.Minute, 701)
	h.signalAfter(8*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.tripInputs) != 1 || len(h.sessions) != 3 {
		t.Fatalf("%d asks, %d sessions; want the one ask and three sessions", len(h.tripInputs), len(h.sessions))
	}
}

// A run the heal pass starts again keeps the findings a human was asked
// about, which Reconcile reads from the card's cases: the same disputed
// finding asks no one again.
func TestARestartedRunAsksNoOneAgainAboutADisputedFinding(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.cfg.MaxSessions = 3
		h.state.DisputesAsked = []string{"5138a4cefdf2"}
		h.reviewResults = []gateresults.Review{disputed3108("c1"), {Verdict: "approve", Commit: "c2"}}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(8*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.tripInputs) != 0 || len(h.sessions) != 2 {
		t.Fatalf("%d asks, %d sessions; want no ask and the finding back to the agent", len(h.tripInputs), len(h.sessions))
	}
}
