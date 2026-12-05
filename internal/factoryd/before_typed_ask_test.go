package factoryd

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A run from before change typed-ask holds its state in words. The words
// give what its routing read of them, by hand, by the rules that read them:
// where the answer serves the next session alone, is a check-in's spend
// stop (a cap's own or the share's), takes the head through the gates
// again, runs the screening again, or buys a session.
func TestAskOfWordsNamesWhatTheRoutingRead(t *testing.T) {
	gate := func(activity string) string {
		return fmt.Sprintf(GateStopped+"%s (attempt 2) past its bound of 10m0s: x", activity)
	}
	none := map[string]any{}
	for _, tc := range []struct {
		name     string
		question string
		kind     CaseKind
		facts    map[string]any
		route    string
	}{
		{"the session cap", CapReachedLadder + "\nlast: x", CaseSessionCap, none, "served"},
		{"the session cap of a run from before the ladder", CapReached + "\nlast: x", CaseSessionCap, none, "served"},
		{"the agent time cap", TimeCapReachedLadder + ": x", CaseAgentTimeCap, none, "served"},
		{"the budget's floor", BudgetRefused + ": raise it", CaseBudgetFloor, none, "served"},
		{"a cap the floor refused before a session", "the day cap cannot fund a call: Answer.\n0.01 EUR of the day's 20.00 EUR is free", CaseBudgetFloor, none, "served"},
		{"a cap that refused the first call at the gateway", capRefused(policy.Refusal{Decision: policy.RefusedDayCap, Reason: "spent"}), CaseOther, none, "buy"},
		{"a model the floor cannot price", floorUnread + "big cannot be read: x", CaseOther, map[string]any{FactFloorUnread: true}, "served"},
		{"a pod that never started", podNeverStarted + "3 sessions in a row waited", CasePodNeverStarted, none, "served"},
		{"the provider's refusal", providerRefused + "6 sessions in a row (status 429): x", CaseProviderRefused, none, "served"},
		{"the platform's ends", platformEnded + "3 in a row.", CasePlatformFault, none, "served"},
		{"an image wait", ImageWaited + "ffmpeg: x", CaseImageWait, none, "buy"},
		{"the share's check-in", CheckinSpendAsk + "the card's spend is above the policy's bound", CaseCheckinShare, none, "spend"},
		{"the deadlock's check-in", CheckinSpendAsk + "x " + DeadlockAskMark + " y", CaseCheckinShare, none, "spend"},
		{"the call cap's check-in", "check-in: " + CheckCallCap + ": check-in call cap reached after 20 calls", CaseCheckinFailed, map[string]any{"reason_kind": CheckCallCap, FactAtCap: true}, "call cap"},
		{"the time cap's check-in", "check-in: " + CheckTimeCap + ": check-in time cap reached after 4m0s", CaseCheckinFailed, map[string]any{"reason_kind": CheckTimeCap, FactAtCap: true}, "call cap"},
		{"a failed check-in's repeat", "check-in: " + CheckTimeCap + ": The restart produced no new commit: the head is still c2", CaseCheckinFailed, map[string]any{"reason_kind": CheckTimeCap}, "spend"},
		{"a bare cap stop", checkinCallCapStop + " after 20 calls", CaseOther, none, "buy"},
		{"an unreadable check-in", "check-in: " + CheckUnreadable + ": x", CaseOther, none, "buy"},
		{"a red head's leaving the queue", leftQueue + " on c1", CaseGateStop, map[string]any{FactLeftQueue: true}, "verify"},
		{"a review gate's stop", gate(ActivityModelReview), CaseGateStop, map[string]any{"gate": ActivityModelReview}, "verify"},
		{"a checks wait's stop", gate(ActivityWaitChecks), CaseGateStop, map[string]any{"gate": ActivityWaitChecks}, "verify"},
		{"a criterion gate's stop", gate(ActivityGateCriteria), CaseOther, none, "buy"},
		{"the screening's stop", gate(ActivityScreen), CaseGateStop, map[string]any{"gate": ActivityScreen}, "screen"},
		{"a reproduction sandbox that cannot start", startRefused + "x " + thenRepro, CaseOther, map[string]any{"gate": ActivityGateReproduction}, "verify"},
		{"a session's start that failed", startRefused + "image pull: not found. " + ThenAnswer, CaseOther, none, "buy"},
		{"a plain ask", "Which file?", CaseOther, none, "buy"},
		{"no ask", "", CaseOther, none, "buy"},
	} {
		got := askOfWords(RunState{Question: tc.question})
		route := "buy"
		switch {
		case got.served():
			route = "served"
		case got.spend():
			route = "spend"
			if got.callCapped() {
				route = "call cap"
			}
		case got.verifies():
			route = "verify"
		case got.screenStop():
			route = "screen"
		}
		if got.Kind != tc.kind || !reflect.DeepEqual(got.Facts, tc.facts) || route != tc.route {
			t.Errorf("%s: ask of %q is %s %v, route %q; want %s %v, route %q", tc.name, tc.question, got.Kind, got.Facts, route, tc.kind, tc.facts, tc.route)
		}
	}
}

// The cap a run from before waits on is the one its question's opening
// names; a refusal names none.
func TestCapResumesOfWords(t *testing.T) {
	for _, decision := range []string{policy.RefusedDayCap, policy.RefusedMonthCap, policy.RefusedProjectCap} {
		why := CapWaitReason(decision, capFloor(decision), "the state", novFirst)
		if got := capResumesOfWords(why); got != decision {
			t.Errorf("capResumesOfWords(%q) = %q, want %q", why, got, decision)
		}
	}
	if got := capResumesOfWords(capRefused(policy.Refusal{Decision: policy.RefusedMonthCap, Reason: "spent"})); got != "" {
		t.Errorf("a refusal a human answers names the cap %q, want none", got)
	}
}

// A typed stop routes on its facts: a cap's stop gives the attempt back
// when the gateway refused the session's first call, and serves the next
// session alone otherwise; a failed check-in's cap buys the session by its
// own ask and verifies the head by a repeat's.
func TestAStopRoutesOnItsFacts(t *testing.T) {
	capStop := Stop{Kind: CaseDayCap, Facts: map[string]any{FactCapAtCall: true, FactCapResumes: policy.RefusedDayCap}}
	if capStop.served() || !capStop.spend() && capStop.verifies() {
		t.Errorf("a cap that refused the first call at the gateway must give the attempt back, and route nowhere else: %+v", capStop)
	}
	for name, s := range map[string]Stop{
		"a cap's wait":                   {Kind: CaseMonthCap, Facts: map[string]any{FactCapResumes: policy.RefusedMonthCap}},
		"a session's cap":                {Kind: CaseSessionCap},
		"a model the floor cannot price": {Kind: CaseOther, Facts: map[string]any{FactFloorUnread: true}},
	} {
		if !s.served() {
			t.Errorf("%s buys a session, want none: %+v", name, s)
		}
		if (Stop{Kind: CaseOther}).served() {
			t.Errorf("a plain ask serves the next session, want a bought one")
		}
	}
	own := CheckinReason(CheckCallCap, "check-in call cap reached after 20 calls", 0, nil, nil)
	if !own.spend() || !own.callCapped() {
		t.Errorf("a failed check-in's cap's own ask is a spend stop that buys the session, want both: %+v", own)
	}
	mark := CheckinStopMark{Kind: CheckCallCap, Tip: "c2", Granted: true}
	if repeat := RepeatAsk(mark, mark); !repeat.spend() || repeat.callCapped() || repeat.Kind != CaseCheckinFailed {
		t.Errorf("a failed check-in's cap repeat verifies the head, not buys the session: %+v", repeat)
	}
	if share := CheckinReason(CheckSpend, "the card's spend is above the policy's bound", 0, nil, nil); !share.spend() || share.callCapped() {
		t.Errorf("the share is a spend stop that verifies the head: %+v", share)
	}
}
