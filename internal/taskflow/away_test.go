package taskflow_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// gone fails an activity from its first try on for d, as while Forgejo or the
// database restarts, and counts the tries.
type gone struct {
	h     *rig
	d     time.Duration
	until time.Time
	tries int
}

func (g *gone) err() error {
	if g.tries++; g.tries == 1 {
		g.until = g.h.now().Add(g.d)
	}
	if g.h.now().Before(g.until) {
		return errors.New("forgejo GET /api/v1/repos/sf/r/pulls/9: connection refused")
	}
	return nil
}

// Tries come at 0, 30, 90, 210 and 450 s. A gap of 5 minutes ends before the
// fifth, and so does one of 6, and the card goes on.
func TestAGateSurvivesFiveMinutesWithoutForgejo(t *testing.T) {
	for _, name := range []string{stepnames.ActivityGateReproduction, stepnames.ActivityGateCriteria, stepnames.ActivityProofsAtMain, stepnames.ActivityWaitChecks, stepnames.ActivityModelReview} {
		t.Run(name, func(t *testing.T) {
			h := newRig(t, func(h *rig) {
				h.state = activityio.RunState{Source: kernel.SourcePlan}
				if name == stepnames.ActivityProofsAtMain {
					h.state.PlanCard = true
					h.sessionResults = []activityio.SessionResult{{Outcome: activityio.OutcomeNoPush, SessionID: "s1"}, pushed("s2", "c2")}
				}
			})
			g := &gone{h: h, d: 5 * time.Minute}
			switch name {
			case stepnames.ActivityGateReproduction:
				h.env.OnActivity(name, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything).Return(
					func(context.Context, string, int64, string, time.Time) (gateresults.ReproResult, error) {
						return gateresults.ReproResult{}, g.err()
					})
			case stepnames.ActivityGateCriteria:
				h.env.OnActivity(name, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
					func(context.Context, string, int64, string, string, time.Time) (gateresults.CriteriaResult, error) {
						return gateresults.CriteriaResult{}, g.err()
					})
			case stepnames.ActivityProofsAtMain:
				h.env.OnActivity(name, mock.Anything, "t1", mock.Anything).Return(
					func(context.Context, string, time.Time) (gateresults.ProofsAtMain, error) {
						return gateresults.ProofsAtMain{}, g.err()
					})
			case stepnames.ActivityWaitChecks:
				h.env.OnActivity(name, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
					func(context.Context, string, string, bool) (activityio.ChecksResult, error) {
						return activityio.ChecksResult{State: activityio.ChecksSuccess}, g.err()
					})
			case stepnames.ActivityModelReview:
				h.env.OnActivity(name, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
					func(context.Context, string, gateresults.PullRequest, string, gateresults.GateResults, []gateresults.Review, int) (gateresults.Review, error) {
						return gateresults.Review{Verdict: "approve", Commit: "c1"}, g.err()
					})
			}
			h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			if final := h.run(); final != "done" || g.tries != 5 {
				t.Fatalf("final = %q after %d tries, reason %q; want done after 5", final, g.tries, h.finals[0][1])
			}
		})
	}
}

// The request of a plan that waits for a human's answers, taken up by a
// restarted run, waits through 5 minutes as well.
func TestAPlanRequestSurvivesFiveMinutesWithoutForgejo(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state = activityio.RunState{Status: "waiting-human"}
		h.taskCfg = &activityio.TaskConfig{Session: policy.SessionPlan}
	})
	g := &gone{h: h, d: 5 * time.Minute}
	h.env.OnActivity(plans.ActivityRequestPlan, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(context.Context, string, int, int64) (plans.PlanRef, error) {
			return plans.PlanRef{Revision: 1, Filed: []int64{41}}, g.err()
		})
	if final := h.run(); final != "done" || g.tries != 5 {
		t.Fatalf("final = %q after %d tries, reason %q; want done after 5", final, g.tries, h.finals[0][1])
	}
}

// The revert of a roll waits through 6 minutes and asks no human.
func TestARollsRevertSurvivesSixMinutesWithoutForgejo(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Roll = true
		h.rolloutResults = []cases.RolloutResult{{Confirmed: false}, {Confirmed: true}}
	})
	g := &gone{h: h, d: 6 * time.Minute}
	h.env.OnActivity(stepnames.ActivityRevertRoll, mock.Anything, "t1", int64(9), mock.Anything).Return(
		func(context.Context, string, int64, string) (cases.RollReverted, error) {
			return cases.RollReverted{PR: 77}, g.err()
		})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "failed" || g.tries != 5 || len(h.asks) != 0 {
		t.Fatalf("final = %q after %d tries, asks %q, reason %q; want the revert after 5 and no ask", final, g.tries, h.asks, h.finals[0][1])
	}
}
