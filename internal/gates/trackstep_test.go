package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

func TestTheTrackStepSendsAPlanCardToThePlanLoopOnce(t *testing.T) {
	r := newRig(t, nil)
	r.gateway.answer(`{"track":"plan"}`)
	res, err := run[gateresults.TrackResult](t, r, stepnames.ActivityDecideTrack, r.task, []string(nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.ToPlan == nil || res.ToPlan.Reason == "" {
		t.Fatalf("result = %+v, want the plan switch with its reason", res)
	}
	step := r.timelineStep(gateresults.StepTrack)
	if step["track"] != policy.TrackPlan {
		t.Fatalf("track step = %v, want the plan track", step)
	}
	if !strings.Contains(step["reason"].(string), "by ") {
		t.Fatalf("track step = %v, want who answered as the reason", step)
	}

	// a call that finds the step answers from it: no second model call
	if res, err = run[gateresults.TrackResult](t, r, stepnames.ActivityDecideTrack, r.task, []string{"an answer the author gave"}); err != nil {
		t.Fatal(err)
	}
	if res.ToPlan == nil || len(r.gateway.asked()) != 1 {
		t.Fatalf("second call = %+v over %d model calls, want the step's answer and one call", res, len(r.gateway.asked()))
	}
}
