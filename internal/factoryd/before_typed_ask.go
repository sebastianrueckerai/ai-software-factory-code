package factoryd

import (
	"context"
	"slices"
	"strings"

	"go.temporal.io/sdk/workflow"
)

// A run from before change typed-ask recorded its state in words: the
// floor's refusal as SessionFunded's text, and a restarted run's last ask
// as its question. The functions here read those words once, where the
// run takes them, into the typed values it works with. They go, with the
// change id pinned, when no run from before the change is open.

// sessionFundedWords is the floor's words, the result the runs from before
// recorded for ActivitySessionFunded.
func (r *Runner) sessionFundedWords(ctx context.Context, taskID, model string) (string, error) {
	f, err := r.Funding(ctx, taskID, model)
	return f.Why, err
}

// fundingOfWords is the floor's refusal a run from before recorded as why.
func fundingOfWords(why string) Funding {
	if why == "" {
		return Funding{}
	}
	for decision, opening := range capRefusals {
		if strings.HasPrefix(why, opening) {
			return Funding{Why: why, Decision: decision}
		}
	}
	return Funding{Why: why, Unread: strings.HasPrefix(why, floorUnread)}
}

// capResumesOfWords is the decision of the cap a reason from before says
// the card waits on, "" when it says none.
func capResumesOfWords(reason string) string {
	for decision, o := range capOpenings {
		if strings.HasPrefix(reason, o.resumes) {
			return decision
		}
	}
	return ""
}

// pushOverBoundMark is the worker's named refusal in a session's summary
// as the runs from before recorded it (cmd/agent-worker): the branch's
// diff against its merge base did not fit the card's line bound even after
// the merge of main.
const pushOverBoundMark = "push refused: over the card's line bound"

// overBoundWords says a session's result from before the change says its
// push was refused over the card's line bound by its summary's words.
func (t *taskRun) overBoundWords(res SessionResult) bool {
	return strings.Contains(res.Summary, pushOverBoundMark)
}

// unfundedWords is unfunded for a run from before the change, whose
// history holds the floor's words as ActivitySessionFunded recorded them.
func (t *taskRun) unfundedWords(model string) Funding {
	t.drainLoads()
	var why string
	if err := workflow.ExecuteActivity(t.short, ActivitySessionFunded, t.taskID, model).Get(t.ctx, &why); err != nil {
		workflow.GetLogger(t.ctx).Warn("read the attempt's funding", "task", t.taskID, "error", err)
		return Funding{}
	}
	return fundingOfWords(why)
}

// AtSessionCap: escalation is the card of a task at its session cap or its
// agent-time cap, the stops whose answer buys the next session.
func AtSessionCap(escalation string) bool {
	return strings.HasPrefix(escalation, CapReached) || strings.HasPrefix(escalation, CapReachedLadder) || AtTimeCap(escalation)
}

// AtTimeCap: escalation is the card of a task at its agent-time cap.
func AtTimeCap(escalation string) bool {
	return strings.HasPrefix(escalation, TimeCapReached) || strings.HasPrefix(escalation, TimeCapReachedLadder)
}

// AtTimeStop: escalation is an agent time stop, an agent's cap or a
// planner out of time, which more room answers.
func AtTimeStop(escalation string) bool {
	return AtTimeCap(escalation) || strings.HasPrefix(escalation, PlannerOutOfTime)
}

// atGateStop: escalation is the gate supervisor's stop of one of the
// verification's gates (actOnGate), not of a session or the screening.
func atGateStop(escalation string) bool {
	return slices.ContainsFunc([]string{ActivityWaitChecks, ActivityGateReproduction, ActivityModelReview, ActivityGateAudit, ActivityMerge},
		func(gate string) bool { return strings.HasPrefix(escalation, GateStopped+gate+" ") })
}

// atScreenStop: escalation is the gate supervisor's stop of the screening.
func atScreenStop(escalation string) bool {
	return strings.HasPrefix(escalation, GateStopped+ActivityScreen+" ")
}

// atQueueLeft: escalation is a red head's leaving the merge queue (leaveRed).
func atQueueLeft(escalation string) bool { return strings.HasPrefix(escalation, leftQueue) }

// atReproStart: escalation is the reproduction gate's sandbox that cannot
// start, not a session's.
func atReproStart(escalation string) bool {
	return strings.HasPrefix(escalation, startRefused) && strings.Contains(escalation, thenRepro)
}

// atCheckinSpend: escalation is a check-in stopped under spend, at its
// call cap or on the budget's share; checkinAnswer says what its answer
// buys.
func atCheckinSpend(escalation string) bool {
	return slices.ContainsFunc(checkinStopAsks, func(p string) bool { return strings.HasPrefix(escalation, p) })
}

// checkinStopAsks open the ask of every check-in spend stop: the repeat's under the
// spend kind, a cap's under its own, and a cap's of a
// run from before the caps had kinds of their own under spend.
var checkinStopAsks = []string{CheckinSpendAsk, "check-in: " + CheckCallCap + ": ", "check-in: " + CheckTimeCap + ": "}

// checkinCapStopOf is the check-in cap stop reason names, checkinCallCapStop
// or checkinTimeCapStop, "" when it names none. The stop opens the reason,
// bare or after a stop ask's label.
func checkinCapStopOf(reason string) string {
	for _, stop := range []string{checkinCallCapStop, checkinTimeCapStop} {
		if strings.HasPrefix(reason, stop) {
			return stop
		}
		for _, p := range checkinStopAsks {
			if strings.HasPrefix(reason, p+stop) {
				return stop
			}
		}
	}
	return ""
}

// atCheckinCallCap: escalation is a check-in stopped at its call cap or
// its time cap, not the budget's share: the answer
// buys the session, whose check-in runs with the policy's calls and time.
func atCheckinCallCap(escalation string) bool {
	return atCheckinSpend(escalation) && (strings.Contains(escalation, checkinCallCapStop) || strings.Contains(escalation, checkinTimeCapStop))
}

// floorRefused: reason is the floor's refusal of a session's start, at the
// card's own budget or at a cap only a human lifts.
func floorRefused(reason string) bool {
	for _, opening := range capRefusals {
		if strings.HasPrefix(reason, opening) {
			return true
		}
	}
	return strings.HasPrefix(reason, BudgetRefused)
}

// label is the kind a check-in's stop names: the word before the first
// ": " of its reason.
func label(reason string) string {
	kind, _, _ := strings.Cut(strings.TrimPrefix(reason, "check-in: "), ": ")
	return kind
}

// askOfWords is RunState.Ask for a run from before the change, whose state
// names its last ask by its question's words only: what the run's routing
// read of them, as the kind and the facts of the stop.
func askOfWords(st RunState) Stop {
	s := Stop{Facts: map[string]any{}}
	q := st.Question
	switch {
	case AtTimeCap(q):
		s.Kind = CaseAgentTimeCap
	case AtSessionCap(q):
		s.Kind = CaseSessionCap
	case strings.HasPrefix(q, floorUnread):
		s.Kind, s.Facts[FactFloorUnread] = CaseOther, true
	case floorRefused(q):
		s.Kind = CaseBudgetFloor
	case strings.HasPrefix(q, podNeverStarted):
		s.Kind = CasePodNeverStarted
	case strings.HasPrefix(q, providerRefused):
		s.Kind = CaseProviderRefused
	case strings.HasPrefix(q, platformEnded):
		s.Kind = CasePlatformFault
	case strings.HasPrefix(q, ImageWaited):
		s.Kind = CaseImageWait
	case strings.HasPrefix(q, CheckinSpendAsk):
		s.Kind = CaseCheckinShare
	case strings.HasPrefix(q, "check-in: "+CheckCallCap+": "), strings.HasPrefix(q, "check-in: "+CheckTimeCap+": "):
		s.Kind, s.Facts["reason_kind"] = CaseCheckinFailed, label(q)
		// the cap's own ask names the cap stop, a repeat's words do not
		if strings.Contains(q, checkinCallCapStop) || strings.Contains(q, checkinTimeCapStop) {
			s.Facts[FactAtCap] = true
		}
	case atQueueLeft(q):
		s.Kind, s.Facts[FactLeftQueue] = CaseGateStop, true
	case atGateStop(q):
		gate, _, _ := strings.Cut(strings.TrimPrefix(q, GateStopped), " ")
		s.Kind, s.Facts["gate"] = CaseGateStop, gate
	case atScreenStop(q):
		s.Kind, s.Facts["gate"] = CaseGateStop, ActivityScreen
	case atReproStart(q):
		s.Kind, s.Facts["gate"] = CaseOther, ActivityGateReproduction
	default:
		s.Kind = CaseOther
	}
	return s
}
