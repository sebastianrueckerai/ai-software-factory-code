package factoryd

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// quietPlanStore holds the plan's read until the activity beats.
type quietPlanStore struct {
	Store
	beat <-chan struct{}
}

func (s quietPlanStore) Task(context.Context, string) (kernel.Task, bool, error) {
	return kernel.Task{ID: "t-plan", Repository: "linkshort/linkshort"}, true, nil
}

func (s quietPlanStore) PlanRevision(context.Context, string, int) (plans.PlanRevision, bool, error) {
	select {
	case <-s.beat:
		return plans.PlanRevision{}, false, nil
	case <-time.After(10 * time.Second):
		return plans.PlanRevision{}, false, errors.New("no heartbeat while the request ran")
	}
}

// Every step of a plan's request is under its heartbeats: a silent attempt
// times out and its retry runs beside it.
func TestRequestPlanBeatsWhileItRuns(t *testing.T) {
	every, record := gateHeartbeatEvery, recordGateHeartbeat
	t.Cleanup(func() { gateHeartbeatEvery, recordGateHeartbeat = every, record })
	beat := make(chan struct{}, 1)
	gateHeartbeatEvery = time.Millisecond
	recordGateHeartbeat = func(context.Context, ...any) {
		select {
		case beat <- struct{}{}:
		default:
		}
	}
	p := &planning{runnerBase: &runnerBase{store: quietPlanStore{beat: beat}}}
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	env.RegisterActivity(p.RequestPlan)
	if _, err := env.ExecuteActivity(p.RequestPlan, "t-plan", 0, int64(0)); err != nil {
		t.Fatal(err)
	}
}
