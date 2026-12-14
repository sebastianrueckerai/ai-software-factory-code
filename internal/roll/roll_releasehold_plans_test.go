package roll_test

import (
	"encoding/json"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestReplanChoiceReadsAReplanAnswer(t *testing.T) {
	for _, c := range []struct {
		value   string
		plan    string
		takeOff bool
		ok      bool
	}{
		{"replan_on_top:t-plan", "t-plan", false, true},
		{"take_off_main:t-plan", "t-plan", true, true},
		{"hold_wait", "", false, false},
		{"replan_on_top:", "", false, false},
		{"deploy_now:t-plan", "", false, false},
	} {
		plan, takeOff, ok := factoryd.ReplanChoice(c.value)
		if plan != c.plan || takeOff != c.takeOff || ok != c.ok {
			t.Errorf("ReplanChoice(%q) = (%q, %v, %v), want (%q, %v, %v)", c.value, plan, takeOff, ok, c.plan, c.takeOff, c.ok)
		}
	}
}

// The hold names what a plan waits on through the successors its cards were
// cut into, not the failed card.
func TestTheHoldNamesTheSuccessorACardWasCutInto(t *testing.T) {
	r := newRkRig(t)
	r.demoPlan()
	r.task(kernel.Task{ID: factoryd.SuccessorID("t-b"), Source: factoryd.SourceSuccessor, Parent: "t-plan", PlanKey: "t-b", Repository: rkDemo, Status: "running", IssueNumber: 50})
	r.at(16, 0)
	r.pass()
	asks := r.asks(rkDemo)
	if len(asks) != 1 {
		t.Fatalf("%d asks, want 1", len(asks))
	}
	plans, err := json.Marshal(asks[0].Detail["plans"])
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"issue":12,"merged":2,"total":4,"waits_on":[{"issue":46,"status":"queued"},{"issue":50,"status":"running"}]}]`
	if string(plans) != want {
		t.Errorf("plans %s, want %s", plans, want)
	}
}
