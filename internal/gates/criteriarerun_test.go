package gates_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// trip runs the runner's OpenTrip. Its third parameter is of a type factoryd does not
// export, so the call goes over the exported method with the zero attempt, as the monitor
// trips a first attempt.
func trip(t *testing.T, r *rig, in factoryd.TripInput) factoryd.TripOutcome {
	t.Helper()
	m := reflect.ValueOf(r.runner).MethodByName("OpenTrip")
	if !m.IsValid() {
		t.Fatal("the runner has no OpenTrip")
	}
	at := reflect.New(m.Type().In(2)).Elem()
	out := m.Call([]reflect.Value{reflect.ValueOf(t.Context()), reflect.ValueOf(in), at})
	return out[0].Interface().(factoryd.TripOutcome)
}

// TestACriteriaCaseWhoseGateJudgedAnotherHeadRerunsTheGateOnMainOnce: the plan-criteria
// case's hold reruns the criteria gate on main's head once, holds its case for the run, and
// reruns nothing for the head the run already judged.
func TestACriteriaCaseWhoseGateJudgedAnotherHeadRerunsTheGateOnMainOnce(t *testing.T) {
	r := g3Setup(t, "done")
	g3Put(r, "t-int", "review", kernel.FactoryDecider, g3Verdict("c1", "review", "met", factoryd.CriterionTest))
	g3Event(r, g3Plan, kernel.EventCriteriaGateRun, r.nowish(), map[string]any{"task": "t-int", "outcome": "ran", "attempt": 1, "commit": "notmainshead", "pr": 0, "cards": g3Mark(r)})
	in := factoryd.TripInput{TaskID: g3Plan, Kind: factoryd.CasePlanCriteria, StateKey: "t-int", Reason: "the plan's criteria"}
	out := trip(t, r, in)
	runs := g3RunsOf(r, g3Plan, "rerun")
	if len(runs) != 1 || runs[0]["commit"] != r.base {
		t.Fatalf("rerun runs %+v, want one naming main's head %s", runs, r.base)
	}
	steps, err := r.pg.CaseSteps(t.Context(), out.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, s := range steps {
		if s.Rung == 0 && strings.HasPrefix(s.Found, "criteria gate run again at main ") {
			found = append(found, s.Found)
		}
	}
	if len(found) != 1 {
		t.Fatalf("case steps %+v, want the rung 0 step of the rerun", steps)
	}
	// the head the run judged is main's now: a second trip reruns nothing
	trip(t, r, in)
	if runs := g3RunsOf(r, g3Plan, "rerun"); len(runs) != 1 {
		t.Fatalf("rerun runs %+v, want the first alone: the head is judged", runs)
	}
}

// g3RunsOf is the details of plan id's criteria gate runs of outcome.
func g3RunsOf(r *rig, id, outcome string) []map[string]any {
	r.t.Helper()
	events, err := r.pg.TaskEventsOfKind(r.t.Context(), id, kernel.EventCriteriaGateRun, 50)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []map[string]any
	for _, e := range events {
		if e.Detail["outcome"] == outcome {
			out = append(out, e.Detail)
		}
	}
	return out
}
