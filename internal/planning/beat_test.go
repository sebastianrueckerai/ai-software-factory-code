package planning_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// quietPlanStore holds the plan's read until the activity beats.
type quietPlanStore struct {
	*factoryd.PGStore
	beat <-chan struct{}
}

func (s quietPlanStore) PlanRevision(ctx context.Context, taskID string, revision int) (plans.PlanRevision, bool, error) {
	select {
	case <-s.beat:
		return s.PGStore.PlanRevision(ctx, taskID, revision)
	case <-time.After(3 * activityio.HeartbeatEvery):
		return plans.PlanRevision{}, false, errors.New("no heartbeat while the request ran")
	}
}

// Every step of a plan's request is under its heartbeats: a silent attempt
// times out and its retry runs beside it.
func TestRequestPlanBeatsWhileItRuns(t *testing.T) {
	w := newWorld(t)
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Track: policy.TrackPlan, Repository: repo, Status: "running"})
	beat := make(chan struct{}, 1)
	r, err := factoryd.NewRunner(w.cfg, quietPlanStore{PGStore: w.pg, beat: beat}, w.kubeC, w.fj, nil, w.objects, w.labelDoor())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.WaitRungs)
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	env.SetTestTimeout(time.Minute)
	env.SetOnActivityHeartbeatListener(func(*activity.Info, converter.EncodedValues) {
		select {
		case beat <- struct{}{}:
		default:
		}
	})
	r.RegisterActivities(env)
	if _, err := env.ExecuteActivity(plans.ActivityRequestPlan, "t-plan", 0, int64(0)); err != nil {
		t.Fatal(err)
	}
}
