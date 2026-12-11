package upkeep_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// followJudgeFlow runs the judgment's activity under the timeout the move's
// workflow gives it.
func followJudgeFlow(ctx workflow.Context, in factoryd.FollowMoveInput, landed factoryd.FollowLanded) (factoryd.FollowVerdict, error) {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 2 * time.Hour, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	var v factoryd.FollowVerdict
	err := workflow.ExecuteActivity(ctx, factoryd.ActivityFollowJudge, in, landed).Get(ctx, &v)
	return v, err
}

// followBubble runs body in a bubble of fake time: the waits of a move cost
// no real time.
func followBubble(t *testing.T, body func(t *testing.T)) {
	t.Helper()
	synctest.Test(t, body)
}

func followEnv(r *followRig) *testsuite.TestWorkflowEnvironment {
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()
	env.SetTestTimeout(30 * 24 * time.Hour)
	r.runner.RegisterActivities(env)
	return env
}

// followMove runs the move's workflow for in to its end. A human's act runs
// at 90 s of the workflow's time.
func followMove(t *testing.T, r *followRig, in factoryd.FollowMoveInput, human ...func()) {
	t.Helper()
	followBubble(t, func(t *testing.T) {
		env := followEnv(r)
		for _, act := range human {
			env.RegisterDelayedCallback(act, 90*time.Second)
		}
		env.RegisterWorkflowWithOptions(factoryd.FollowMoveWorkflow, workflow.RegisterOptions{Name: "FollowMove"})
		env.ExecuteWorkflow("FollowMove", in)
		if !env.IsWorkflowCompleted() || env.GetWorkflowError() != nil {
			t.Fatalf("completed %v, err %v", env.IsWorkflowCompleted(), env.GetWorkflowError())
		}
	})
}

// followLand merges the move's pull request and answers the merge.
func followLand(t *testing.T, r *followRig, in factoryd.FollowMoveInput) factoryd.FollowLanded {
	t.Helper()
	r.report(in.Head, followStatus{followCheck, "success", ""})
	landed, err := r.runner.FollowLand(context.Background(), in)
	if err != nil || landed.Why != "" {
		t.Fatalf("landed = %+v, %v", landed, err)
	}
	return landed
}

// followJudge merges the move's pull request and judges the merge, both in
// one bubble of fake time. during runs between them, once the merge stands.
func followJudge(t *testing.T, r *followRig, in factoryd.FollowMoveInput, during func(landed factoryd.FollowLanded)) (v factoryd.FollowVerdict, landed factoryd.FollowLanded) {
	t.Helper()
	followBubble(t, func(t *testing.T) {
		landed = followLand(t, r, in)
		if during != nil {
			during(landed)
		}
		env := followEnv(r)
		env.RegisterWorkflow(followJudgeFlow)
		env.ExecuteWorkflow(followJudgeFlow, in, landed)
		if err := env.GetWorkflowError(); err != nil {
			t.Fatal(err)
		}
		if err := env.GetWorkflowResult(&v); err != nil {
			t.Fatal(err)
		}
	})
	return v, landed
}

// followOpened is a rig whose first run opened the pull request of the move.
func followOpened(t *testing.T, files map[string]string) (*followRig, factoryd.FollowMoveInput) {
	t.Helper()
	r := newFollowRig(t, files)
	r.mustRun("cron")
	started := r.moves.Started()
	if len(started) != 1 {
		t.Fatalf("the pass started %v", started)
	}
	return r, started[0]
}
