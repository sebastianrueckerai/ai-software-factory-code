package factoryd

import (
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Every composer of a stop names the kind of its case and the facts that
// kind reads. By hand, each want is the kind the ask's source and its
// reason's opening gave before stops named their kinds: the agent's ask
// agent_escalate, its question to the author agent_request_info, a session
// cap's and an agent-time cap's heads, a planner out of time, each cap's
// opening, the budget's refusal, the provider's, the pod's, the platform's,
// no answer, the content filter, the image wait, a dependency failed or
// closed, the gate supervisor's stop with its gate, the screening, a failed
// check-in checkin_failed, the spend's share checkin_share, a repeat under
// the deadlock's mark findings_repeated, a policy class policy_class, and
// any other check-in checkin_human; any other stop other. The facts are the
// sessions a stop counts in a row, a gate's try, bound and diagnosis, the
// tool card of an image wait, the cap a wait ends on by itself, and the
// unread floor.
func TestEveryStopNamesItsKindAndFacts(t *testing.T) {
	session := func(out sessionOutcome) Stop {
		res := sessionResult(sessionSpec{id: "s1"}, out)
		return Stop{Reason: res.Reason, Kind: res.Kind}
	}
	escalate := func(kind TripKind, reason string) sessionOutcome {
		return sessionOutcome{trip: &Trip{Kind: kind}, decision: &Decision{Action: ActionEscalate, Reason: reason}}
	}
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	capped := func(decision string) Stop {
		return CapRefusalReason(CapRefusal{Refusal: policy.Refusal{Decision: decision, Reason: "the state"}, At: at})
	}
	checkin := func(kind, reason string) Stop {
		cap := time.Duration(0)
		if kind == CheckTimeCap {
			cap = 10 * time.Minute
		}
		return CheckinReason(kind, reason, cap, nil, nil)
	}
	repeat := func(kind string, granted bool) Stop {
		return RepeatAsk(CheckinStopMark{Kind: kind, Tip: "c1", Granted: granted}, CheckinStopMark{Kind: kind, Tip: "c1"})
	}
	deaths := []DeathRecord{{Rule: RuleGuardKill, At: at}, {Rule: RuleGuardKill, At: at}, {Rule: RuleGuardKill, At: at}}
	run := &taskRun{}
	kinds := func(k string) map[string]any { return map[string]any{"reason_kind": k} }
	for _, tc := range []struct {
		name  string
		stop  Stop
		kind  CaseKind
		facts map[string]any
	}{
		{"the agent's ask", session(escalate(TripAgentEscalation, AgentAsk{Question: "Which file?", Reason: "open", Recommendation: "a.txt"}.reason())), CaseAgentEscalate, nil},
		{"the agent's question to the author", session(escalate(TripAgentInfoRequest, InfoRequestReason("Which browser?", "the steps", "the version"))), CaseAgentRequestInfo, nil},
		{"the supervisor's escalation", session(escalate(TripLoop, "the agent runs one command again and again")), CaseOther, nil},
		{"a refused start", session(sessionOutcome{start: &startFailure{step: StepImagePull, text: "start failed: image pull: not found"}}), CaseOther, nil},
		{"the budget's refused start", session(sessionOutcome{start: &startFailure{step: stepBudget, text: BudgetRefused + ": 0.02 EUR left"}}), CaseBudgetFloor, nil},
		{"the content filter", session(sessionOutcome{result: &harness.Result{Summary: "error 1301: unsafe or sensitive content"}}), CaseContentFilter, nil},
		{"the session cap", CapStopReason(CapReachedLadder, "the review asked for changes", nil, []string{"the test is red"}), CaseSessionCap, nil},
		{"the session cap of a run from before the ladder", run.sessionCapCard(CapReached, "the review asked for changes", nil), CaseSessionCap, nil},
		{"the agent-time cap", CapStopReason(TimeCapReachedLadder, "the session ran out of time", nil, nil), CaseAgentTimeCap, nil},
		{"the agent-time cap of a run from before the ladder", CapStopReason(TimeCapReached, "the session ran out of time", nil, nil), CaseAgentTimeCap, nil},
		{"the planner out of time", run.plannerTimeCard(TaskUsage{}), CaseAgentTimeCap, nil},
		{"the day cap", capped(policy.RefusedDayCap), CaseDayCap, map[string]any{FactCapResumes: policy.RefusedDayCap, FactCapAtCall: true}},
		{"the month cap", capped(policy.RefusedMonthCap), CaseMonthCap, map[string]any{FactCapResumes: policy.RefusedMonthCap, FactCapAtCall: true}},
		{"the project's month cap", capped(policy.RefusedProjectCap), CaseProjectCap, map[string]any{FactCapResumes: policy.RefusedProjectCap, FactCapAtCall: true}},
		{"the month cap a human answers", Stop{Reason: capRefused(policy.Refusal{Decision: policy.RefusedMonthCap, Reason: "the state"}), Kind: capKind(policy.RefusedMonthCap)}, CaseMonthCap, nil},
		{"the floor's wait on the day cap", capWaitStop(policy.RefusedDayCap, CapWaitReason(policy.RefusedDayCap, capFloor(policy.RefusedDayCap), "the state", at)), CaseDayCap, map[string]any{FactCapResumes: policy.RefusedDayCap}},
		{"the budget's floor", (Funding{Why: BudgetRefused + ": 0.02 EUR left"}).Stop(), CaseBudgetFloor, nil},
		{"a model the floor cannot price", (Funding{Why: floorUnread + "big cannot be read: no price", Unread: true}).Stop(), CaseOther, map[string]any{FactFloorUnread: true}},
		{"the provider's refusals", ProviderRefusedReason(6, 429, "budget exhausted"), CaseProviderRefused, map[string]any{FactInARow: 6}},
		{"no model answer", NoAnswerReason(3, "the stream ended"), CaseNoAnswer, map[string]any{FactInARow: 3}},
		{"a pod that never started", PodNeverStartedReason(3, "0/3 nodes are available"), CasePodNeverStarted, map[string]any{FactInARow: 3}},
		{"the platform's ends", PlatformEndedReason(deaths), CasePlatformFault, map[string]any{FactInARow: 3}},
		{"an image with no pin", ImageWaitAsk(ImagePark{Target: "rg"}), CaseImageWait, nil},
		{"an image a tool card adds", ImageWaitAsk(ImagePark{Target: "rg", Tool: "ripgrep", ToolTask: "t9", ToolIssue: 9}), CaseImageWait, map[string]any{FactToolCard: 9, FactTool: "ripgrep"}},
		{"a failed dependency", DepFailedReason(Dependency{TaskID: "t-a", Issue: 5, Key: "links", Status: "failed"}), CaseDependencyFailed, nil},
		{"a closed dependency", DepEndedReason(Dependency{Issue: 5, Key: "links", Status: "closed"}), CaseDependencyClosed, nil},
		{"the gate supervisor's stop", GateStopReason(GateTrip{Activity: ActivityModelReview, Attempt: 3, Bound: 20 * time.Minute}, GateDecision{Diagnosis: "the review timed out"}),
			CaseGateStop, map[string]any{"gate": ActivityModelReview, FactAttempt: 3, FactBound: "20m0s", FactDiagnosis: "the review timed out"}},
		{"the screening", ScreeningReason([]string{"the issue asks for a token"}, nil), CaseScreeningSuspect, nil},
		{"the spend's share", checkin(CheckSpend, spentStop), CaseCheckinShare, nil},
		{"the call cap", checkin(CheckCallCap, "check-in call cap reached after 20 calls"), CaseCheckinFailed, map[string]any{"reason_kind": CheckCallCap, FactAtCap: true}},
		{"the time cap", checkin(CheckTimeCap, CheckinTimeCapStop(10*time.Minute)), CaseCheckinFailed, map[string]any{"reason_kind": CheckTimeCap, FactAtCap: true, FactCap: "10m0s"}},
		{"an unreadable answer", checkin(CheckUnreadable, "check-in answer unreadable: no JSON"), CaseCheckinFailed, kinds(CheckUnreadable)},
		{"a policy class", checkin(CheckPolicyClass, "the change touches a migration"), CasePolicyClass, kinds(CheckPolicyClass)},
		{"a key the factory lacks", checkin(CheckAccess, "the card needs a key the factory lacks"), CaseCheckinHuman, kinds(CheckAccess)},
		{"a gate's check-in", checkin(CheckInGate, "the review keeps its concerns"), CaseCheckinHuman, kinds(CheckInGate)},
		{"the restart's repeat", repeat(CheckSpend, true), CaseCheckinShare, nil},
		{"the deadlock's repeat", repeat(CheckSpend, false), CaseFindingsRepeated, nil},
		{"a policy class's restart repeat", repeat(CheckPolicyClass, true), CaseCheckinShare, nil},
		{"the time cap's restart repeat", repeat(CheckTimeCap, true), CaseCheckinFailed, kinds(CheckTimeCap)},
		{"an unreadable answer's restart repeat", repeat(CheckUnreadable, true), CaseCheckinFailed, kinds(CheckUnreadable)},
	} {
		if tc.stop.Reason == "" || tc.stop.Kind != tc.kind || !reflect.DeepEqual(tc.stop.Facts, tc.facts) {
			t.Errorf("%s: %q names %s %v; want %s %v", tc.name, tc.stop.Reason, tc.stop.Kind, tc.stop.Facts, tc.kind, tc.facts)
		}
	}
}

// A trip that names no kind opens no case: the code that words a stop
// names its kind.
func TestTripCaseRefusesAStopWithNoKind(t *testing.T) {
	card := Task{ID: "t1", Kind: "agent", IssueNumber: 3}
	if _, err := TripCase(card, CaseFacts{}, TripInput{TaskID: card.ID, Reason: "the check cannot pass"}, func(s string) string { return s }); err == nil {
		t.Fatal("TripCase of a stop with no kind = nil error")
	}
	c, err := TripCase(card, CaseFacts{}, GateStopReason(GateTrip{Activity: ActivityWaitChecks, Attempt: 1, Bound: time.Hour}, GateDecision{Diagnosis: "no runner"}).Input(),
		func(s string) string { return s })
	if err != nil || c.Kind != CaseGateStop || c.Facts["gate"] != ActivityWaitChecks || c.Facts["source"] != nil {
		t.Fatalf("TripCase = %s %v, %v; want the gate stop with its gate and no source", c.Kind, c.Facts, err)
	}
}

// A gate's stop past its bound is the refused review's when the newest
// review of the head raised findings: its face then offers to overrule the
// review. A review of another head, or one with no findings, does not.
func TestAGateStopNamesTheRefusedReview(t *testing.T) {
	trip := GateTrip{Activity: ActivityModelReview, Attempt: 3, Bound: 20 * time.Minute}
	d := GateDecision{Diagnosis: "the review hangs", Answer: "continue"}
	concerns := Review{Commit: "c1", Verdict: "concerns", Findings: []string{"the test is red"}}
	for name, tc := range map[string]struct {
		run  *taskRun
		want bool
	}{
		"the head's refused review":   {&taskRun{head: "c1", reviews: []Review{concerns}}, true},
		"a review that names no head": {&taskRun{head: "c1", reviews: []Review{{Verdict: "concerns", Findings: []string{"x"}}}}, true},
		"another head's review":       {&taskRun{head: "c2", reviews: []Review{concerns}}, false},
		"a review with no findings":   {&taskRun{head: "c1", reviews: []Review{{Commit: "c1", Verdict: "concerns"}}}, false},
		"an approving review":         {&taskRun{head: "c1", reviews: []Review{{Commit: "c1", Verdict: "approve", Findings: []string{"x"}}}}, false},
		"no review":                   {&taskRun{head: "c1"}, false},
	} {
		s := tc.run.gateStop(trip, d)
		if _, got := s.Facts[FactReviewRefused]; got != tc.want || s.Kind != CaseGateStop || s.Reason != GateStopReason(trip, d).Reason {
			t.Errorf("%s: the stop is %s with facts %v, want the gate stop %s the refused review's fact", name, s.Kind, s.Facts,
				map[bool]string{true: "with", false: "without"}[tc.want])
		}
	}
}

// The lines of a face read the stop's facts, never its words: a gate stop's
// try and bound, the sessions in a row a stop counts, the tool card of an
// image wait and the time cap of a check-in. A case without the fact gives
// no line.
func TestFaceLinesReadTheFacts(t *testing.T) {
	of := func(kind CaseKind, facts map[string]any) Facts {
		f := Facts{CaseFacts: CaseFacts{Kind: kind}, Case: Case{Kind: kind, Facts: facts}}
		f.Gate, _ = facts["gate"].(string)
		return f
	}
	for name, tc := range map[string]struct {
		f    Facts
		line func(Facts) string
		want string
	}{
		"a gate's try and bound":        {of(CaseGateStop, map[string]any{"gate": ActivityModelReview, FactAttempt: 3, FactBound: "20m0s"}), gateLine, "The review ran longer than its 20 minutes on its third try."},
		"a gate stop without its facts": {of(CaseGateStop, map[string]any{"gate": ActivityModelReview, "reason": "The gate supervisor stopped review (attempt 3) past its bound of 20m0s: x"}), gateLine, ""},
		"a try with no ordinal":         {of(CaseGateStop, map[string]any{"gate": ActivityMerge, FactAttempt: 9, FactBound: "90m0s"}), gateLine, "The merge ran longer than its 1 hour and 30 minutes on try 9."},
		"a refused review's gate stop":  {of(CaseGateStop, map[string]any{"gate": ActivityModelReview, FactAttempt: 3, FactBound: "20m0s", FactReviewRefused: true}), gateLine, "The review still raises findings on the newest change."},
		"sessions in a row":             {of(CaseProviderRefused, map[string]any{FactInARow: 6}), inARow, "6 starts in a row failed."},
		"no count":                      {of(CaseProviderRefused, map[string]any{"reason": "the model provider refused the first call of 6 sessions in a row"}), inARow, ""},
		"a tool card's image":           {of(CaseImageWait, map[string]any{FactToolCard: 9, FactTool: "ripgrep"}), imageWaitLine, "It waited 24 hours for #9 to add ripgrep to its image, then stopped."},
		"an image with no tool card":    {of(CaseImageWait, nil), imageWaitLine, "It waited 24 hours for its image, then stopped."},
		"a check-in's time cap":         {of(CaseCheckinFailed, map[string]any{"reason_kind": CheckTimeCap, FactCap: "10m0s"}), checkFailedLine, "The check of the last session stopped at its time limit of 10 minutes."},
		"a time cap with no figure":     {of(CaseCheckinFailed, map[string]any{"reason_kind": CheckTimeCap, "reason": "check-in: checkin_time_cap: check-in time cap reached after 10m0s"}), checkFailedLine, "The check of the last session stopped at its time limit."},
	} {
		if got := tc.line(tc.f); got != tc.want {
			t.Errorf("%s: line = %q, want %q", name, got, tc.want)
		}
	}
	for name, tc := range map[string]struct {
		f    Facts
		want string
	}{
		"a gate's stop":          {of(CaseGateStop, map[string]any{"gate": ActivityModelReview}), "The review ran past its time limit. How should the card go on?"},
		"a red head's":           {of(CaseGateStop, map[string]any{FactLeftQueue: true}), "The pull request left the merge queue with red checks. How should the card go on?"},
		"a refused review's":     {of(CaseGateStop, map[string]any{"gate": ActivityModelReview, FactReviewRefused: true}), "The review keeps raising findings on this card. How should it go on?"},
		"a stop that names none": {of(CaseGateStop, nil), "A step of the work ran past its time limit. How should the card go on?"},
	} {
		if got := gateAsk(tc.f); got != tc.want {
			t.Errorf("%s: ask = %q, want %q", name, got, tc.want)
		}
	}
	checks := of(CaseGateStop, map[string]any{"gate": ActivityWaitChecks, FactAttempt: 1, FactBound: "20m0s", FactDiagnosis: "five of six checks are green."})
	if got := gateStory(checks).Reason; got != "The gate supervisor's reason: Five of six checks are green." {
		t.Errorf("a gate supervisor's stop: story reason %q, want the diagnosis quoted whole under the gate supervisor", got)
	}
	red := of(CaseGateStop, map[string]any{FactLeftQueue: true, "reason": "the checks are still red after the merge queue's turns on c1"})
	if got := gateStory(red); got.Reason != "The stop's reason: The checks are still red after the merge queue's turns on c1." {
		t.Errorf("a stop the factory worded: story reason %q, want its words quoted whole under the stop", got.Reason)
	}
}
