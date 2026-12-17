package factoryd

import (
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// Every composer of a stop names the kind of its case and the facts that kind reads. Each
// want is the kind the ask's source and its reason's opening give. The facts are counts,
// gate fields, an image wait's tool card, a wait's own cap and the unread floor.
func TestEveryStopNamesItsKindAndFacts(t *testing.T) {
	session := func(out sessionOutcome) cases.Stop {
		res := sessionResult(sessionSpec{id: "s1"}, out)
		return cases.Stop{Reason: res.Reason, Kind: res.Kind}
	}
	escalate := func(kind sessionfacts.TripKind, reason string) sessionOutcome {
		return sessionOutcome{trip: &sessionfacts.Trip{Kind: kind}, decision: &sessionfacts.Decision{Action: sessionfacts.ActionEscalate, Reason: reason}}
	}
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	capped := func(decision string) cases.Stop {
		return CapRefusalReason(plans.CapRefusal{Refusal: policy.Refusal{Decision: decision, Reason: "the state"}, At: at})
	}
	checkin := func(kind, reason string) cases.Stop {
		cap := time.Duration(0)
		if kind == sessionfacts.CheckTimeCap {
			cap = 10 * time.Minute
		}
		return CheckinReason(kind, reason, cap, nil, nil)
	}
	repeat := func(kind string, granted bool) cases.Stop {
		return RepeatAsk(activityio.CheckinStopMark{Kind: kind, Tip: "c1", Granted: granted}, activityio.CheckinStopMark{Kind: kind, Tip: "c1"})
	}
	deaths := []kube.DeathRecord{{Rule: kube.RuleGuardKill, At: at}, {Rule: kube.RuleGuardKill, At: at}, {Rule: kube.RuleGuardKill, At: at}}
	run := &taskRun{}
	kinds := func(k string) map[string]any { return map[string]any{"reason_kind": k} }
	for _, tc := range []struct {
		name  string
		stop  cases.Stop
		kind  casekinds.CaseKind
		facts map[string]any
	}{
		{"the agent's ask", session(escalate(sessionfacts.TripAgentEscalation, cases.AgentAsk{Question: "Which file?", Reason: "open", Recommendation: "a.txt"}.ReasonText())), casekinds.CaseAgentEscalate, nil},
		{"the agent's question to the author", session(escalate(sessionfacts.TripAgentInfoRequest, cases.InfoRequestReason("Which browser?", "the steps", "the version"))), casekinds.CaseAgentRequestInfo, nil},
		{"the supervisor's escalation", session(escalate(sessionfacts.TripLoop, "the agent runs one command again and again")), casekinds.CaseOther, nil},
		{"a refused start", session(sessionOutcome{start: &sessionfacts.StartFailure{Step: sessionfacts.StepImagePull, Text: "start failed: image pull: not found"}}), casekinds.CaseOther, nil},
		{"the budget's refused start", session(sessionOutcome{start: &sessionfacts.StartFailure{Step: sessionfacts.StepBudget, Text: BudgetRefused + ": 0.02 EUR left"}}), casekinds.CaseBudgetFloor, nil},
		{"the content filter", session(sessionOutcome{result: &harness.Result{Summary: "error 1301: unsafe or sensitive content"}}), casekinds.CaseContentFilter, nil},
		{"the session cap", CapStopReason(CapReachedLadder, "the review asked for changes", nil, []string{"the test is red"}), casekinds.CaseSessionCap, nil},
		{"the session cap of a run from before the ladder", run.sessionCapCard(CapReached, "the review asked for changes", nil), casekinds.CaseSessionCap, nil},
		{"the agent-time cap", CapStopReason(TimeCapReachedLadder, "the session ran out of time", nil, nil), casekinds.CaseAgentTimeCap, nil},
		{"the agent-time cap of a run from before the ladder", CapStopReason(TimeCapReached, "the session ran out of time", nil, nil), casekinds.CaseAgentTimeCap, nil},
		{"the planner out of time", run.plannerTimeCard(kernel.TaskUsage{}), casekinds.CaseAgentTimeCap, nil},
		{"the day cap", capped(policy.RefusedDayCap), casekinds.CaseDayCap, map[string]any{money.FactCapResumes: policy.RefusedDayCap, cases.FactCapAtCall: true}},
		{"the month cap", capped(policy.RefusedMonthCap), casekinds.CaseMonthCap, map[string]any{money.FactCapResumes: policy.RefusedMonthCap, cases.FactCapAtCall: true}},
		{"the project's month cap", capped(policy.RefusedProjectCap), casekinds.CaseProjectCap, map[string]any{money.FactCapResumes: policy.RefusedProjectCap, cases.FactCapAtCall: true}},
		{"the month cap a human answers", cases.Stop{Reason: money.CapRefused(policy.Refusal{Decision: policy.RefusedMonthCap, Reason: "the state"}), Kind: money.CapKind(policy.RefusedMonthCap)}, casekinds.CaseMonthCap, nil},
		{"the floor's wait on the day cap", capWaitStop(policy.RefusedDayCap, money.CapWaitReason(policy.RefusedDayCap, money.CapFloor(policy.RefusedDayCap), "the state", at)), casekinds.CaseDayCap, map[string]any{money.FactCapResumes: policy.RefusedDayCap}},
		{"the budget's floor", (activityio.Funding{Why: BudgetRefused + ": 0.02 EUR left"}).Stop(), casekinds.CaseBudgetFloor, nil},
		{"a model the floor cannot price", (activityio.Funding{Why: floorUnread + "big cannot be read: no price", Unread: true}).Stop(), casekinds.CaseOther, map[string]any{casekinds.FactFloorUnread: true}},
		{"the provider's refusals", ProviderRefusedReason(6, 429, "budget exhausted"), casekinds.CaseProviderRefused, map[string]any{cases.FactInARow: 6}},
		{"no model answer", NoAnswerReason(3, "the stream ended"), casekinds.CaseNoAnswer, map[string]any{cases.FactInARow: 3}},
		{"a pod that never started", PodNeverStartedReason(3, "0/3 nodes are available"), casekinds.CasePodNeverStarted, map[string]any{cases.FactInARow: 3}},
		{"the platform's ends", PlatformEndedReason(deaths), casekinds.CasePlatformFault, map[string]any{cases.FactInARow: 3}},
		{"an image with no pin", ImageWaitAsk(activityio.ImagePark{Target: "rg"}), casekinds.CaseImageWait, nil},
		{"an image a tool card adds", ImageWaitAsk(activityio.ImagePark{Target: "rg", Tool: "ripgrep", ToolTask: "t9", ToolIssue: 9}), casekinds.CaseImageWait, map[string]any{cases.FactToolCard: 9, cases.FactTool: "ripgrep"}},
		{"a failed dependency", DepFailedReason(plans.Dependency{TaskID: "t-a", Issue: 5, Key: "links", Status: "failed"}), casekinds.CaseDependencyFailed, nil},
		{"a closed dependency", DepEndedReason(plans.Dependency{Issue: 5, Key: "links", Status: "closed"}), casekinds.CaseDependencyClosed, nil},
		{"the gate supervisor's stop", GateStopReason(gateresults.GateTrip{Activity: stepnames.ActivityModelReview, Attempt: 3, Bound: 20 * time.Minute}, gateresults.GateDecision{Diagnosis: "the review timed out"}),
			casekinds.CaseGateStop, map[string]any{"gate": stepnames.ActivityModelReview, cases.FactAttempt: 3, cases.FactBound: "20m0s", cases.FactDiagnosis: "the review timed out"}},
		{"the screening", ScreeningReason([]string{"the issue asks for a token"}, nil), casekinds.CaseScreeningSuspect, nil},
		{"the spend's share", checkin(sessionfacts.CheckSpend, spentStop), casekinds.CaseCheckinShare, nil},
		{"the call cap", checkin(sessionfacts.CheckCallCap, "check-in call cap reached after 20 calls"), casekinds.CaseCheckinFailed, map[string]any{"reason_kind": sessionfacts.CheckCallCap, cases.FactAtCap: true}},
		{"the time cap", checkin(sessionfacts.CheckTimeCap, sessionfacts.CheckinTimeCapStop(10*time.Minute)), casekinds.CaseCheckinFailed, map[string]any{"reason_kind": sessionfacts.CheckTimeCap, cases.FactAtCap: true, cases.FactCap: "10m0s"}},
		{"an unreadable answer", checkin(sessionfacts.CheckUnreadable, "check-in answer unreadable: no JSON"), casekinds.CaseCheckinFailed, kinds(sessionfacts.CheckUnreadable)},
		{"a policy class", checkin(sessionfacts.CheckPolicyClass, "the change touches a migration"), casekinds.CasePolicyClass, kinds(sessionfacts.CheckPolicyClass)},
		{"a key the factory lacks", checkin(sessionfacts.CheckAccess, "the card needs a key the factory lacks"), casekinds.CaseCheckinHuman, kinds(sessionfacts.CheckAccess)},
		{"a gate's check-in", checkin(sessionfacts.CheckInGate, "the review keeps its concerns"), casekinds.CaseCheckinHuman, kinds(sessionfacts.CheckInGate)},
		{"the restart's repeat", repeat(sessionfacts.CheckSpend, true), casekinds.CaseCheckinShare, nil},
		{"the deadlock's repeat", repeat(sessionfacts.CheckSpend, false), casekinds.CaseFindingsRepeated, nil},
		{"a policy class's restart repeat", repeat(sessionfacts.CheckPolicyClass, true), casekinds.CaseCheckinShare, nil},
		{"the time cap's restart repeat", repeat(sessionfacts.CheckTimeCap, true), casekinds.CaseCheckinFailed, kinds(sessionfacts.CheckTimeCap)},
		{"an unreadable answer's restart repeat", repeat(sessionfacts.CheckUnreadable, true), casekinds.CaseCheckinFailed, kinds(sessionfacts.CheckUnreadable)},
	} {
		if tc.stop.Reason == "" || tc.stop.Kind != tc.kind || !reflect.DeepEqual(tc.stop.Facts, tc.facts) {
			t.Errorf("%s: %q names %s %v; want %s %v", tc.name, tc.stop.Reason, tc.stop.Kind, tc.stop.Facts, tc.kind, tc.facts)
		}
	}
}

// A gate's stop past its bound is the refused review's when the newest
// review of the head raised findings: its face then offers to overrule the
// review. A review of another head, or one with no findings, does not.
func TestAGateStopNamesTheRefusedReview(t *testing.T) {
	trip := gateresults.GateTrip{Activity: stepnames.ActivityModelReview, Attempt: 3, Bound: 20 * time.Minute}
	d := gateresults.GateDecision{Diagnosis: "the review hangs", Answer: "continue"}
	concerns := gateresults.Review{Commit: "c1", Verdict: "concerns", Findings: []string{"the test is red"}}
	for name, tc := range map[string]struct {
		run  *taskRun
		want bool
	}{
		"the head's refused review":   {&taskRun{head: "c1", reviews: []gateresults.Review{concerns}}, true},
		"a review that names no head": {&taskRun{head: "c1", reviews: []gateresults.Review{{Verdict: "concerns", Findings: []string{"x"}}}}, true},
		"another head's review":       {&taskRun{head: "c2", reviews: []gateresults.Review{concerns}}, false},
		"a review with no findings":   {&taskRun{head: "c1", reviews: []gateresults.Review{{Commit: "c1", Verdict: "concerns"}}}, false},
		"an approving review":         {&taskRun{head: "c1", reviews: []gateresults.Review{{Commit: "c1", Verdict: "approve", Findings: []string{"x"}}}}, false},
		"no review":                   {&taskRun{head: "c1"}, false},
	} {
		s := tc.run.gateStop(trip, d)
		if _, got := s.Facts[cases.FactReviewRefused]; got != tc.want || s.Kind != casekinds.CaseGateStop || s.Reason != GateStopReason(trip, d).Reason {
			t.Errorf("%s: the stop is %s with facts %v, want the gate stop %s the refused review's fact", name, s.Kind, s.Facts,
				map[bool]string{true: "with", false: "without"}[tc.want])
		}
	}
}
