package gates_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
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

// attempts counts the attempts of every activity.
type attempts struct {
	interceptor.WorkerInterceptorBase
	n int
}

type attempted struct {
	interceptor.ActivityInboundInterceptorBase
	of *attempts
}

func (a *attempts) InterceptActivity(_ context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	return &attempted{interceptor.ActivityInboundInterceptorBase{Next: next}, a}
}

func (a *attempted) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	a.of.n++
	return a.Next.ExecuteActivity(ctx, in)
}

// A reproduction whose pod the platform took down, whose worker could not
// reach a service, or whose cluster API answers 500 keeps the five attempts of
// its policy. A pod that ended with no report has the reproduction's own two.
func TestAReproductionKeepsItsAttemptsWhileThePlatformFailsIt(t *testing.T) {
	unreachable, err := json.Marshal(harness.WorkerEnvelope{Type: "result", Result: &harness.Result{Summary: "start failed: fetch: 502", Step: "fetch", Transient: true}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		pod   podScript
		tries int
	}{
		"the platform took the pod":  {podScript{status: `{"phase":"Failed","podIP":"127.0.0.1","conditions":[{"type":"DisruptionTarget","status":"True","reason":"PreemptionByScheduler"}]}`}, 5},
		"Forgejo answered no fetch":  {podRuns(string(unreachable) + "\n"), 5},
		"the API server answers 500": {podScript{refuse: "etcd has no leader", code: 500}, 5},
		"no report":                  {podScript{status: `{"phase":"Failed","podIP":"127.0.0.1"}`}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			c := g2Pods(t, r)
			g2ReproCard(r, "go test ./internal/x -run TestY")
			c.script(tc.pod, tc.pod, tc.pod, tc.pod, tc.pod)
			synctest.Test(t, func(t *testing.T) {
				var ts testsuite.WorkflowTestSuite
				env := ts.NewTestWorkflowEnvironment()
				env.SetTestTimeout(time.Minute)
				counted := &attempts{}
				env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{&factoryd.TerminalForgejoErrors{}, counted}})
				r.runner.RegisterActivities(env)
				env.ExecuteWorkflow(func(ctx workflow.Context) error {
					return workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
						RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumAttempts: 5}}), stepnames.ActivityGateReproduction, r.task, r.pr, r.head).Get(ctx, nil)
				})
				if env.GetWorkflowError() == nil || counted.n != tc.tries {
					t.Fatalf("%d attempts, error %v; want %d and the error", counted.n, env.GetWorkflowError(), tc.tries)
				}
			})
		})
	}
}
