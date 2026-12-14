package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// slowChecks makes the checks wait last d on the workflow's clock.
func slowChecks(h *rig, d time.Duration) {
	h.env.OnActivity(factoryd.ActivityWaitChecks, mock.Anything, "t1", mock.Anything, mock.Anything).After(d).
		Return(factoryd.ChecksResult{State: factoryd.ChecksSuccess}, nil)
}

// supervisorAnswers answers each SuperviseGate call in order, the last repeating,
// and records what it was offered.
func supervisorAnswers(h *rig, offered *[]string, decisions ...factoryd.GateDecision) {
	h.env.OnActivity(factoryd.ActivitySuperviseGate, mock.Anything, "t1", mock.Anything).Return(
		func(_ context.Context, _ string, in factoryd.GateSupervision) (factoryd.GateDecision, error) {
			*offered = append(*offered, fmt.Sprintf("%s wait=%v retry=%v", in.Trip.Activity, in.CanWait, in.CanRetry))
			return decisions[min(len(*offered), len(decisions))-1], nil
		})
}

// tripAfter signals the trip of activity's nth run after d.
func tripAfter(h *rig, d time.Duration, activity string, n int, alert int64) {
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(factoryd.SignalGateBound, factoryd.GateTrip{Activity: activity, ActivityID: fmt.Sprintf("%s-%d", activity, n),
			Attempt: 1, AlertID: alert, Bound: 30 * time.Second})
	}, d)
}

// A run offers the supervisor one wait and one retry: the first trip of a
// session may do either, after a wait only a retry is left. The checks wait
// is never offered a wait: its own bound already holds the supervisor's budget.
func TestARunOffersTheSupervisorOneWaitAndOneRetry(t *testing.T) {
	h := newRig(t, nil)
	h.env.OnActivity(factoryd.ActivityMerge, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		After(90*time.Second).Return(factoryd.MergeResult{Merged: true, By: "sebastian"}, nil)
	var offered []string
	supervisorAnswers(h, &offered,
		factoryd.GateDecision{Action: factoryd.ActionWait, Diagnosis: "running"},
		factoryd.GateDecision{Action: factoryd.ActionWait, Diagnosis: "running"})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	tripAfter(h, time.Hour+20*time.Second, factoryd.ActivityMerge, 1, 1)
	tripAfter(h, time.Hour+40*time.Second, factoryd.ActivityMerge, 1, 2)
	h.runLoose()
	if len(offered) < 1 || offered[0] != "Merge wait=true retry=true" {
		t.Fatalf("offered = %q; the first trip may wait or retry", offered)
	}
	if len(offered) < 2 || offered[1] != "Merge wait=false retry=true" {
		t.Fatalf("offered = %q; after a wait only a retry is left", offered)
	}
}

func TestTheChecksWaitIsOfferedNoWait(t *testing.T) {
	h := newRig(t, nil)
	slowChecks(h, 30*time.Minute)
	var offered []string
	supervisorAnswers(h, &offered, factoryd.GateDecision{Action: factoryd.ActionWait, Diagnosis: "running"})
	tripAfter(h, 11*time.Minute, factoryd.ActivityWaitChecks, 1, 1)
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	h.runLoose()
	if len(offered) != 1 || offered[0] != "WaitChecks wait=false retry=true" {
		t.Fatalf("offered = %q; the checks wait takes a retry and no wait", offered)
	}
}

// A cancel fails the task with the diagnosis at once: the checks wait is
// cancelled, not waited for.
func TestACancelledGateFailsTheTaskAtOnce(t *testing.T) {
	h := newRig(t, nil)
	slowChecks(h, 30*time.Minute)
	var offered []string
	supervisorAnswers(h, &offered, factoryd.GateDecision{Action: factoryd.ActionCancel, Diagnosis: "no runner serves the label"})
	start := h.now()
	tripAfter(h, 11*time.Minute, factoryd.ActivityWaitChecks, 1, 1)
	if final := h.run(); final != "failed" || h.now().Sub(start) >= 30*time.Minute {
		t.Fatalf("final = %q after %s; want failed before the checks end", final, h.now().Sub(start))
	}
	if want := "the gate supervisor cancelled WaitChecks: no runner serves the label"; h.finals[0][1] != want {
		t.Fatalf("reason = %q, want %q", h.finals[0][1], want)
	}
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
			supervisorAnswers(h, &offered, factoryd.GateDecision{Action: factoryd.ActionEscalate,
				Diagnosis: "the worker pod waits for an image", Recommendation: "check the pull secret"})
		}, "The gate supervisor stopped WaitChecks (attempt 1) past its bound of 30s: the worker pod waits for an image"},
		{"failure", func(h *rig) {
			h.env.OnActivity(factoryd.ActivitySuperviseGate, mock.Anything, "t1", mock.Anything).
				Return(factoryd.GateDecision{}, errors.New("store down"))
		}, "the gate supervisor failed: store down"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newRig(t, nil)
			slowChecks(h, 30*time.Minute)
			c.call(h)
			tripAfter(h, 11*time.Minute, factoryd.ActivityWaitChecks, 1, 1)
			h.answerCaseAfter(time.Hour, 701)
			h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
			if final := h.runLoose(); final != "done" {
				t.Fatalf("final = %q; want done", final)
			}
			if len(h.asks) != 1 || !strings.Contains(h.asks[0], c.want) {
				t.Fatalf("asks = %q, want one holding %q", h.asks, c.want)
			}
		})
	}
}

// A human's answer to a gate's escalation runs that gate again on the same commit, not a new
// session: the agent has nothing to change, and the gate used no agent time.
func TestAnAnsweredGateEscalationRunsTheGateAgainOnTheSameCommit(t *testing.T) {
	h := newRig(t, nil)
	var waits []string
	wait := func(_ context.Context, _, sha string, _ bool) (factoryd.ChecksResult, error) {
		waits = append(waits, sha)
		return factoryd.ChecksResult{State: factoryd.ChecksSuccess}, nil
	}
	h.env.OnActivity(factoryd.ActivityWaitChecks, mock.Anything, "t1", mock.Anything, mock.Anything).After(30 * time.Minute).Return(wait).Once()
	h.env.OnActivity(factoryd.ActivityWaitChecks, mock.Anything, "t1", mock.Anything, mock.Anything).Return(wait)
	var offered []string
	supervisorAnswers(h, &offered, factoryd.GateDecision{Action: factoryd.ActionEscalate, Diagnosis: "no runner"})
	tripAfter(h, 11*time.Minute, factoryd.ActivityWaitChecks, 1, 1)
	h.answerCaseAfter(time.Hour, 701)
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.runLoose(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	if len(h.sessions) != 1 || !slices.Equal(waits, []string{"c1", "c1"}) {
		t.Fatalf("sessions %d, check waits on %v; want one session and the wait again on c1", len(h.sessions), waits)
	}
}

// A merge's escalation answered runs the merge again, on the approval that stands: no second
// approval is asked.
func TestAnAnsweredMergeEscalationMergesOnTheStandingApproval(t *testing.T) {
	h := newRig(t, nil)
	var merges []string
	merge := func(_ context.Context, _ string, pr int64, commit, approver, _ string, _ []string) (factoryd.MergeResult, error) {
		merges = append(merges, fmt.Sprintf("%d %s %s", pr, commit, approver))
		return factoryd.MergeResult{Merged: true, By: approver}, nil
	}
	h.env.OnActivity(factoryd.ActivityMerge, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		After(20 * time.Minute).Return(merge).Once()
	h.env.OnActivity(factoryd.ActivityMerge, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(merge)
	var offered []string
	supervisorAnswers(h, &offered, factoryd.GateDecision{Action: factoryd.ActionEscalate, Diagnosis: "forge hangs"})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	tripAfter(h, time.Hour+5*time.Minute, factoryd.ActivityMerge, 4, 1)
	h.answerCaseAfter(2*time.Hour, 701)
	if final := h.runLoose(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	if len(h.askedBy) != 1 || len(merges) == 0 || merges[len(merges)-1] != "9 c1 sebastian" {
		t.Fatalf("approvals asked %v, merges %v; want one approval and the merge on it", h.askedBy, merges)
	}
}

// A trip of an activity that is not running, or left from one that ended, never reaches the
// supervisor, and its alert is resolved: an alert left open would page a human for a gate that
// is long past.
func TestATripNoRunTakesResolvesItsAlertAndAsksNoSupervisor(t *testing.T) {
	h := newRig(t, nil)
	slowChecks(h, 30*time.Minute)
	var offered []string
	supervisorAnswers(h, &offered, factoryd.GateDecision{Action: factoryd.ActionWait, Diagnosis: "running"})
	tripAfter(h, 5*time.Minute, factoryd.ActivityMerge, 1, 41)
	tripAfter(h, 6*time.Minute, factoryd.ActivityRunSession, 9, 42)
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	h.runLoose()
	if len(offered) != 0 {
		t.Fatalf("offered = %q, want no supervisor call", offered)
	}
	var alerts []int64
	for _, d := range h.dropTrips {
		alerts = append(alerts, d.AlertID)
	}
	if !slices.Contains(alerts, 41) || !slices.Contains(alerts, 42) {
		t.Fatalf("resolved alerts = %v, want 41 and 42", alerts)
	}
}
