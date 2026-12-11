package gates_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestTheCriteriaGateSkipsACardNoPlanFiled(t *testing.T) {
	r := newRig(t, nil)
	res, err := run[factoryd.CriteriaResult](t, r, factoryd.ActivityGateCriteria, r.task, r.pr, r.head, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "no plan filed" || len(res.Findings) != 0 || res.Escalate != "" {
		t.Fatalf("result = %+v", res)
	}
	if got := r.timelineStep("gate_criteria")["skipped"]; got != "no plan filed" {
		t.Fatalf("timeline skipped = %v", got)
	}
	if c := r.comments(); len(c) != 0 {
		t.Fatalf("comments = %q", c)
	}
}
