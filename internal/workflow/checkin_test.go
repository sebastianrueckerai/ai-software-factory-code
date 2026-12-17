package workflow_test

import (
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A run restarted at a check-in stop with the kept mark asks at the second
// equal stop, so the card does not loop its stop silently.
func TestARestartedRunFormsTheDeadlockAskAtTheSecondEqualStop(t *testing.T) {
	stop := func(session string) activityio.SessionResult {
		return activityio.SessionResult{Outcome: activityio.OutcomeCheckinHuman, SessionID: session,
			CheckIn: &gateresults.CheckInOutcome{Decision: cases.RungHandUp, ReasonKind: sessionfacts.CheckGoalConflict,
				Reason: "the objective contradicts the review"}}
	}
	// the first run stops and asks once
	first := newRig(t, func(h *rig) {
		h.taskCfg = &activityio.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder,
			Session: policy.SessionCode, Stages: rigStages(), Queue: policy.QueueNone, CheckIn: time.Minute}
		h.sessionResults = []activityio.SessionResult{stop("s1")}
	})
	first.signalAfter(time.Hour, stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "sebastian"})
	if final := first.run(); final != "closed" || len(first.asks) != 1 {
		t.Fatalf("the first run = %q with %d asks, want closed at its one stop", final, len(first.asks))
	}
	// the run restarts at the stop's mark; its pending ask becomes the
	// deadlock ask, and the equal stop asks again
	second := newRig(t, func(h *rig) {
		h.taskCfg = &activityio.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder,
			Session: policy.SessionCode, Stages: rigStages(), Queue: policy.QueueNone, CheckIn: time.Minute}
		h.state = activityio.RunState{
			Status:      "waiting-human",
			Question:    "the objective contradicts the review",
			CheckinMark: &activityio.CheckinStopMark{Kind: sessionfacts.CheckGoalConflict, Tip: "c1"},
			PR:          gateresults.PullRequest{Number: 9}, Head: "c1"}
		h.sessionResults = []activityio.SessionResult{stop("s1")}
	})
	second.signalAfter(30*time.Minute, stepnames.SignalHumanComment, activityio.TaskSignal{Author: "sebastian", Body: "go on", Comment: 602, At: second.now()})
	second.signalAfter(24*time.Hour, stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "sebastian"})
	final := second.run()
	if final != "closed" || len(second.asks) == 0 {
		t.Fatalf("the restarted run = %q with %d asks, want the deadlock ask at the equal stop", final, len(second.asks))
	}
	if !strings.Contains(second.asks[len(second.asks)-1], factoryd.DeadlockAskMark) {
		t.Fatalf("ask = %q, want the deadlock ask's mark", second.asks[len(second.asks)-1])
	}
}

// A healed run whose head the gates already judged is not judged again:
// verify returns the head it adopted and the stages run on it.
func TestVerifyReturnsTheAdoptedHead(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state = activityio.RunState{Status: "in-review", PR: gateresults.PullRequest{Number: 9}, Head: "c1"}
		h.branchHead = "c2"
		moved := false
		h.policyErr = func() error {
			if moved {
				return nil
			}
			moved = true
			return temporal.NewNonRetryableApplicationError("pull request #9's head moved to c2 after its checks passed on c1", "head-moved", nil)
		}
	})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done on the adopted head", final)
	}
	if len(h.sessions) != 0 {
		t.Fatalf("sessions = %d, want none: the adopted head needed no session", len(h.sessions))
	}
	if len(h.policies) != 2 {
		t.Fatalf("policy gates = %d, want every gate run again on c2", len(h.policies))
	}
	if len(h.checksRead) != 1 || h.checksRead[0] != "c2" {
		t.Fatalf("checks = %v, want them read on the adopted head c2 only", h.checksRead)
	}
}
