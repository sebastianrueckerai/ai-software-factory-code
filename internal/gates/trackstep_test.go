package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestTheTrackStepSendsAPlanCardToThePlanLoopOnce(t *testing.T) {
	r := newRig(t, nil)
	r.gateway.answer(`{"track":"plan"}`)
	res, err := run[factoryd.TrackResult](t, r, factoryd.ActivityDecideTrack, r.task, []string(nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.ToPlan == nil || res.ToPlan.Reason == "" {
		t.Fatalf("result = %+v, want the plan switch with its reason", res)
	}
	step := r.timelineStep(factoryd.StepTrack)
	if step["track"] != policy.TrackPlan {
		t.Fatalf("track step = %v, want the plan track", step)
	}
	if !strings.Contains(step["reason"].(string), "by ") {
		t.Fatalf("track step = %v, want who answered as the reason", step)
	}

	// a call that finds the step answers from it: no second model call
	if res, err = run[factoryd.TrackResult](t, r, factoryd.ActivityDecideTrack, r.task, []string{"an answer the author gave"}); err != nil {
		t.Fatal(err)
	}
	if res.ToPlan == nil || len(r.gateway.asked()) != 1 {
		t.Fatalf("second call = %+v over %d model calls, want the step's answer and one call", res, len(r.gateway.asked()))
	}
}

func TestATrackStepWithNoAnswerKeepsTheCardDirectAndStartsNoSession(t *testing.T) {
	r := newRig(t, nil)
	if _, err := run[factoryd.TrackResult](t, r, factoryd.ActivityDecideTrack, r.task, []string(nil)); err == nil {
		t.Fatal("a step with no answer errs, and the workflow lets the card run as filed")
	}
	if tl := r.timeline(); strings.Contains(tl, `"step":"`+factoryd.StepTrack+`"`) {
		t.Fatalf("the timeline holds a track step: %s", tl)
	}
}
