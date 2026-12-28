package taskflow_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// updateCard is a queued update card whose move makes commit m1.
func updateCard(h *rig) {
	h.state = activityio.RunState{Status: "queued", Source: kernel.SourceBump, Bump: true}
	h.moved = taskflow.BumpMoved{Commit: "m1"}
}

func redChecks(onMain bool) activityio.ChecksResult {
	return activityio.ChecksResult{State: activityio.ChecksFailure, Findings: []string{"check \"test\": failure\n--- FAIL: TestX"},
		Failed: []activityio.FailedCheck{{Name: "test", Tail: "--- FAIL: TestX", OnMain: onMain}}}
}

// An update card whose checks are green makes its move, opens its pull
// request and merges with no session.
func TestAGreenUpdateCardMergesWithNoSession(t *testing.T) {
	h := newRig(t, updateCard)
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "operator", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final %q, finals %v", final, h.finals)
	}
	if !slices.Equal(h.states, []string{"running", "in-review"}) || !slices.Equal(h.prsOpened, []string{"m1"}) || len(h.sessions) != 0 ||
		!slices.Equal(h.merges, []string{"9 m1 operator"}) || len(h.bumpDrops) != 0 {
		t.Errorf("states %v, pull requests %v, %d sessions, merges %v, drops %v: want the move's pull request merged with no session and no drop",
			h.states, h.prsOpened, len(h.sessions), h.merges, h.bumpDrops)
	}
}

// A pull request that holds the factory's own move alone merges once its checks
// are green: no review reads it and nobody approves it. After a session's change
// the card gets its review and asks.
func TestTheFactorysOwnMoveMergesWithNoApproval(t *testing.T) {
	auto := gateresults.PolicyGate{Class: policy.ClassNormal, Outcome: policy.OutcomeAuto, MergeRule: policy.MergeAuto, OwnMove: true}
	h := newRig(t, func(h *rig) { updateCard(h); h.policyGate = auto })
	if final := h.run(); final != "done" || h.reviews != 0 || h.approvalAsks != 0 || !slices.Equal(h.merges, []string{"9 m1 " + gateresults.AutoApprover}) {
		t.Errorf("final %q, %d reviews, %d asks, merges %v; want the merge gate's own merge", final, h.reviews, h.approvalAsks, h.merges)
	}
	changed, asks, class := auto, auto, auto
	changed.OwnMove, asks.MergeRule = false, policy.MergeHuman
	class.Class, class.Outcome = policy.ClassHigh, policy.OutcomeRequiresApproval
	for name, gate := range map[string]gateresults.PolicyGate{"after a session": changed, "a project whose human merges": asks, "a class that keeps its human": class} {
		h = newRig(t, func(h *rig) { updateCard(h); h.policyGate = gate })
		h.signalAfter(3*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "operator", PR: 9})
		if final := h.run(); final != "done" || h.reviews != 1 || h.approvalAsks != 1 || !slices.Equal(h.merges, []string{"9 m1 operator"}) {
			t.Errorf("%s: final %q, %d reviews, %d asks, merges %v; want one of each", name, final, h.reviews, h.approvalAsks, h.merges)
		}
	}
}

// The pause of a part's move holds back the pods of the move again and again,
// more often than a move has attempts. The card waits for each end of it and
// then makes its move.
func TestAnUpdateCardWaitsForThePauseOfAMove(t *testing.T) {
	h := newRig(t, updateCard)
	held, waited := 0, 0
	h.env.RegisterActivityWithOptions(func(context.Context, string) (taskflow.BumpMoved, error) {
		if held++; held <= 12 {
			return taskflow.BumpMoved{}, temporal.NewNonRetryableApplicationError("the update pod did not start", activityio.PauseHeldErrType, nil)
		}
		return h.moved, nil
	}, activity.RegisterOptions{Name: taskflow.ActivityBumpMove, DisableAlreadyRegisteredCheck: true})
	h.env.RegisterActivityWithOptions(func(context.Context) error { waited++; return nil }, activity.RegisterOptions{Name: stepnames.ActivityAwaitPause})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "operator", PR: 9})
	if final := h.run(); final != "done" || held != 13 || waited != 12 {
		t.Fatalf("final %q after %d tries and %d waits, finals %v; want done after 13 and 12", final, held, waited, h.finals)
	}
}

// Red checks run once more; red again they are recorded once and go to a
// session on the same card. The session's own red head goes back to the next
// session at once, as any card's does.
func TestARedUpdateCardStartsASessionWithTheLog(t *testing.T) {
	h := newRig(t, func(h *rig) {
		updateCard(h)
		h.checksResults = []activityio.ChecksResult{redChecks(false), redChecks(false), redChecks(false), {State: activityio.ChecksSuccess}}
	})
	h.signalAfter(3*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "operator", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final %q, finals %v", final, h.finals)
	}
	if h.reruns != 1 || len(h.bumpReds) != 1 || !slices.Equal(h.bumpReds[0], redChecks(false).Failed) {
		t.Errorf("%d re-runs, bump_red %v: want one of each, with the failed check", h.reruns, h.bumpReds)
	}
	if len(h.sessions) != 2 {
		t.Fatalf("%d sessions, want the red move's and the red head's of that session", len(h.sessions))
	}
	if in := h.sessions[0]; in.Attempt != 1 || len(in.Findings) != 1 || !strings.Contains(in.Findings[0], "--- FAIL: TestX") {
		t.Errorf("the first session's input %+v, want attempt 1 with the check's log", in)
	}
}

// Red checks that all fail on main too are not the move's: the card ends
// failed before any session, and records no red.
func TestAnUpdateCardOnARedMainFailsWithNoSession(t *testing.T) {
	h := newRig(t, func(h *rig) {
		updateCard(h)
		h.checksResults = []activityio.ChecksResult{redChecks(true)}
	})
	if final := h.run(); final != "failed" || len(h.sessions) != 0 || h.reruns != 1 || len(h.bumpReds) != 0 || !slices.Equal(h.bumpDrops, []bool{false}) {
		t.Errorf("final %q (%v), %d sessions, %d re-runs, reds %v, drops asked %v: want failed after one re-run with no session",
			final, h.finals, len(h.sessions), h.reruns, h.bumpReds, h.bumpDrops)
	}
}

// A move main holds already ends the card done, and one that cannot be made
// ends it failed; neither opens a pull request.
func TestAnUpdateCardWithNothingToVerifyEndsAtItsStart(t *testing.T) {
	h := newRig(t, func(h *rig) {
		updateCard(h)
		h.moved = taskflow.BumpMoved{Current: "main abc has nothing left to move for go"}
	})
	if final := h.run(); final != "done" || h.finals[0][1] != "main abc has nothing left to move for go" || len(h.prsOpened) != 0 || len(h.bumpDrops) != 0 {
		t.Errorf("final %q, finals %v, pull requests %v, drops %v", final, h.finals, h.prsOpened, h.bumpDrops)
	}
	h = newRig(t, func(h *rig) { updateCard(h); h.moveErr = activityio.TerminalError("the store lacks go1.26.11") })
	if final := h.run(); final != "failed" || h.finals[0][1] != "the update could not make the move: the store lacks go1.26.11" || len(h.prsOpened) != 0 {
		t.Errorf("final %q, finals %v, pull requests %v", final, h.finals, h.prsOpened)
	}
}

// A review finding on a green move starts the first session, and the red
// push of that session is its own: it goes to the next session at once, with
// no extra re-run and no record of the move's red.
func TestASessionsRedPushIsNotTheMoves(t *testing.T) {
	green := activityio.ChecksResult{State: activityio.ChecksSuccess}
	h := newRig(t, func(h *rig) {
		updateCard(h)
		h.reviewResults = []gateresults.Review{{Verdict: "concerns", Findings: []string{"the new version renamed Open"}, Commit: "m1"}, {Verdict: "approve", Commit: "c2"}}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
		h.checksResults = []activityio.ChecksResult{green, redChecks(false), green}
	})
	h.signalAfter(3*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "operator", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final %q, finals %v", final, h.finals)
	}
	if len(h.sessions) != 2 || h.reruns != 0 || len(h.bumpReds) != 0 {
		t.Errorf("%d sessions, %d re-runs, bump_red %v: want the finding's session, the red push's, and neither of the rest", len(h.sessions), h.reruns, h.bumpReds)
	}
}

// Only a cause of the move's own asks for its drop: a gate that refuses the
// change, or a human's close of the pull request. An error of a step, or
// checks that never finish, is none, also after a session.
func TestAFailureTellsWhetherItIsTheMoves(t *testing.T) {
	afterSession := []activityio.ChecksResult{redChecks(false), redChecks(false)}
	for name, tc := range map[string]struct {
		change func(*rig)
		own    bool
	}{
		"the checks never finish after a session": {func(h *rig) {
			h.checksResults = append(slices.Clone(afterSession), activityio.ChecksResult{State: activityio.ChecksTimeout})
		}, false},
		"the forge fails the policy gate's read": {func(h *rig) {
			h.policyErr = func() error { return activityio.TerminalError("forgejo 502") }
		}, false},
		"the forge refuses the pull request after a session": {func(h *rig) {
			h.checksResults = afterSession
			h.openErr = func(calls int) error {
				if calls == 1 {
					return nil
				}
				return activityio.TerminalError("forgejo 502")
			}
		}, false},
		"the policy forbids a path of the move": {func(h *rig) {
			h.policyGate = gateresults.PolicyGate{Class: "forbidden", Outcome: policy.OutcomeForbidden, Paths: []string{"secret/x"}}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRig(t, func(h *rig) { updateCard(h); tc.change(h) })
			if final := h.run(); final != "failed" || !slices.Equal(h.bumpDrops, []bool{tc.own}) {
				t.Errorf("final %q (%v), the move's own %v; want failed and %v", final, h.finals, h.bumpDrops, tc.own)
			}
		})
	}
	h := newRig(t, updateCard)
	h.signalAfter(time.Hour, stepnames.SignalPRClosed, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "failed" || !slices.Equal(h.bumpDrops, []bool{true}) {
		t.Errorf("a human's close of the pull request: final %q, the move's own %v; want failed and true", final, h.bumpDrops)
	}
}
