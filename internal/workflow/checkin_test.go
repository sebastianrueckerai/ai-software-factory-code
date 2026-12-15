package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A run restarted at a check-in stop with the kept mark asks at the second
// equal stop, so the card does not loop its stop silently.
func TestARestartedRunFormsTheDeadlockAskAtTheSecondEqualStop(t *testing.T) {
	stop := func(session string) factoryd.SessionResult {
		return factoryd.SessionResult{Outcome: factoryd.OutcomeCheckinHuman, SessionID: session,
			CheckIn: &factoryd.CheckInOutcome{Decision: factoryd.RungHandUp, ReasonKind: factoryd.CheckGoalConflict,
				Reason: "the objective contradicts the review"}}
	}
	// the first run stops and asks once
	first := newRig(t, func(h *rig) {
		h.taskCfg = &factoryd.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder,
			Session: policy.SessionCode, Stages: rigStages(), Queue: policy.QueueNone, CheckIn: time.Minute}
		h.sessionResults = []factoryd.SessionResult{stop("s1")}
	})
	first.signalAfter(time.Hour, factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "sebastian"})
	if final := first.run(); final != "closed" || len(first.asks) != 1 {
		t.Fatalf("the first run = %q with %d asks, want closed at its one stop", final, len(first.asks))
	}
	// the run restarts at the stop's mark; its pending ask becomes the
	// deadlock ask, and the equal stop asks again
	second := newRig(t, func(h *rig) {
		h.taskCfg = &factoryd.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder,
			Session: policy.SessionCode, Stages: rigStages(), Queue: policy.QueueNone, CheckIn: time.Minute}
		h.state = factoryd.RunState{
			Status:      "waiting-human",
			Question:    "the objective contradicts the review",
			CheckinMark: &factoryd.CheckinStopMark{Kind: factoryd.CheckGoalConflict, Tip: "c1"},
			PR:          factoryd.PullRequest{Number: 9}, Head: "c1"}
		h.sessionResults = []factoryd.SessionResult{stop("s1")}
	})
	second.signalAfter(30*time.Minute, factoryd.SignalHumanComment, factoryd.TaskSignal{Author: "sebastian", Body: "go on", Comment: 602, At: second.now()})
	second.signalAfter(24*time.Hour, factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "sebastian"})
	final := second.run()
	if final != "closed" || len(second.asks) == 0 {
		t.Fatalf("the restarted run = %q with %d asks, want the deadlock ask at the equal stop", final, len(second.asks))
	}
	if !strings.Contains(second.asks[len(second.asks)-1], factoryd.DeadlockAskMark) {
		t.Fatalf("ask = %q, want the deadlock ask's mark", second.asks[len(second.asks)-1])
	}
}
