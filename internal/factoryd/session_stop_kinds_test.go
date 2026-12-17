package factoryd

import (
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// Every composer of a session's stop names the kind of its case: the ask's
// source and its reason's opening give it. The state machine's composers are
// internal/taskflow's test.
func TestASessionStopNamesItsKindAndFacts(t *testing.T) {
	session := func(out sessionOutcome) cases.Stop {
		res := sessionResult(sessionSpec{id: "s1"}, out)
		return cases.Stop{Reason: res.Reason, Kind: res.Kind}
	}
	escalate := func(kind sessionfacts.TripKind, reason string) sessionOutcome {
		return sessionOutcome{trip: &sessionfacts.Trip{Kind: kind}, decision: &sessionfacts.Decision{Action: sessionfacts.ActionEscalate, Reason: reason}}
	}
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
		{"the budget's refused start", session(sessionOutcome{start: &sessionfacts.StartFailure{Step: sessionfacts.StepBudget, Text: activityio.BudgetRefused + ": 0.02 EUR left"}}), casekinds.CaseBudgetFloor, nil},
		{"the content filter", session(sessionOutcome{result: &harness.Result{Summary: "error 1301: unsafe or sensitive content"}}), casekinds.CaseContentFilter, nil},
	} {
		if tc.stop.Reason == "" || tc.stop.Kind != tc.kind || !reflect.DeepEqual(tc.stop.Facts, tc.facts) {
			t.Errorf("%s: %q names %s %v; want %s %v", tc.name, tc.stop.Reason, tc.stop.Kind, tc.stop.Facts, tc.kind, tc.facts)
		}
	}
}
