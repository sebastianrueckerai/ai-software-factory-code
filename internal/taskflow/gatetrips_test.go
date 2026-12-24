package taskflow_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// slowChecks makes the checks wait last d on the workflow's clock.
func slowChecks(h *rig, d time.Duration) {
	h.env.OnActivity(stepnames.ActivityWaitChecks, mock.Anything, "t1", mock.Anything, mock.Anything).After(d).
		Return(activityio.ChecksResult{State: activityio.ChecksSuccess}, nil)
}

// supervisorAnswers answers each SuperviseGate call in order, the last repeating,
// and records what it was offered.
func supervisorAnswers(h *rig, offered *[]string, decisions ...gateresults.GateDecision) {
	h.env.OnActivity(stepnames.ActivitySuperviseGate, mock.Anything, "t1", mock.Anything).Return(
		func(_ context.Context, _ string, in gateresults.GateSupervision) (gateresults.GateDecision, error) {
			*offered = append(*offered, fmt.Sprintf("%s wait=%v retry=%v", in.Trip.Activity, in.CanWait, in.CanRetry))
			return decisions[min(len(*offered), len(decisions))-1], nil
		})
}

// tripAfter signals the trip of activity's nth run after d.
func tripAfter(h *rig, d time.Duration, activity string, n int, alert int64) {
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(gateresults.SignalGateBound, gateresults.GateTrip{Activity: activity, ActivityID: fmt.Sprintf("%s-%d", activity, n),
			Attempt: 1, AlertID: alert, Bound: 30 * time.Second})
	}, d)
}

// An escalation asks a human with the diagnosis and the recommendation, and a
// supervisor that cannot answer escalates too: neither leaves the card waiting
// on nobody.
func TestAnEscalatedOrUnansweredGateAsksAHuman(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(*rig)
		want string
	}{
		{"escalate", func(h *rig) {
			var offered []string
			supervisorAnswers(h, &offered, gateresults.GateDecision{Action: sessionfacts.ActionEscalate,
				Diagnosis: "the worker pod waits for an image", Recommendation: "check the pull secret"})
		}, "The gate supervisor stopped WaitChecks (attempt 1) past its bound of 30s: the worker pod waits for an image"},
		{"failure", func(h *rig) {
			h.env.OnActivity(stepnames.ActivitySuperviseGate, mock.Anything, "t1", mock.Anything).
				Return(gateresults.GateDecision{}, errors.New("store down"))
		}, "the gate supervisor failed: store down"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRig(t, nil)
			slowChecks(h, 30*time.Minute)
			c.call(h)
			tripAfter(h, 11*time.Minute, stepnames.ActivityWaitChecks, 1, 1)
			h.answerCaseAfter(time.Hour, 701)
			h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			if final := h.runLoose(); final != "done" {
				t.Fatalf("final = %q; want done", final)
			}
			if len(h.asks) != 1 || !strings.Contains(h.asks[0], c.want) {
				t.Fatalf("asks = %q, want one holding %q", h.asks, c.want)
			}
		})
	}
}

// A criteria gate whose runner pod finds no room ends its activity at
// once; the workflow waits for a runner pod's room in the step of its own
// and runs the gate again on that room, and the card merges: two gate runs
// and one wait for a runner pod's room beside the one for the session's
// pod, all three at one place in line, the time of the gate's first run.
func TestAGateWhosePodFindsNoRoomWaitsForItOutsideItsActivity(t *testing.T) {
	var lines []time.Time
	h := newRig(t, func(h *rig) { h.state = activityio.RunState{Source: kernel.SourcePlan} })
	h.env.OnActivity(stepnames.ActivityGateCriteria, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, _ string, _ int64, _, _ string, line time.Time) (gateresults.CriteriaResult, error) {
			if lines = append(lines, line); len(lines) == 1 {
				return gateresults.CriteriaResult{}, temporal.NewNonRetryableApplicationError("waits for a node: no node has 4Gi of memory free", sessionfacts.ErrRoomLost, nil)
			}
			return gateresults.CriteriaResult{}, nil
		})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(lines) != 2 || lines[0].IsZero() || !lines[1].Equal(lines[0]) || len(h.gateRooms) != 1 || !h.gateRooms[0].Equal(lines[0]) || h.rooms != 1 {
		t.Fatalf("gate runs in line from %v, runner waits from %v, session waits %d; want two runs and one wait from one time and one session wait", lines, h.gateRooms, h.rooms)
	}
}
