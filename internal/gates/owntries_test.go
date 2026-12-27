package gates_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// An activity whose attempt is dear has its own few attempts for a failure of
// its own. The five of its policy are for a part of the cluster that is away.
func TestOnlyAGapGetsTheFurtherAttempts(t *testing.T) {
	gap := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	fault := errors.New("the answer has no verdict")
	for name, tc := range map[string]struct {
		activity string
		err      error
		tries    int
	}{
		"a screening's fault":  {stepnames.ActivityScreen, fault, 2},
		"a screening's gap":    {stepnames.ActivityScreen, gap, 5},
		"a review's fault":     {stepnames.ActivityModelReview, fault, 3},
		"a review's gap":       {stepnames.ActivityModelReview, gap, 5},
		"a proof run's fault":  {stepnames.ActivityGateCriteria, fault, 2},
		"a merge's own policy": {stepnames.ActivityMerge, fault, 5},
	} {
		t.Run(name, func(t *testing.T) {
			var ts testsuite.WorkflowTestSuite
			env := ts.NewTestWorkflowEnvironment()
			env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{&factoryd.TerminalForgejoErrors{}}})
			tries := 0
			env.RegisterActivityWithOptions(func(context.Context) error { tries++; return tc.err }, activity.RegisterOptions{Name: tc.activity})
			env.ExecuteWorkflow(func(ctx workflow.Context) error {
				return workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
					RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumAttempts: 5}}), tc.activity).Get(ctx, nil)
			})
			if env.GetWorkflowError() == nil || tries != tc.tries {
				t.Fatalf("%d attempts, error %v; want %d and the error", tries, env.GetWorkflowError(), tc.tries)
			}
		})
	}
}
