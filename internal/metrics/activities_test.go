package metrics_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
)

func activityEnv(it interceptor.WorkerInterceptor) *testsuite.TestActivityEnvironment {
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{it}})
	return env
}

// heldActivity runs activity name on its own environment until release is closed; entered closes once it runs.
func heldActivity(it interceptor.WorkerInterceptor, name string) (entered <-chan struct{}, release func(), done <-chan error) {
	in, rel, out := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	env := activityEnv(it)
	env.RegisterActivityWithOptions(func(ctx context.Context) error {
		close(in)
		<-rel
		return nil
	}, activity.RegisterOptions{Name: name})
	go func() { _, err := env.ExecuteActivity(name); out <- err }()
	return in, func() { close(rel) }, out
}

func awaitClosed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("activity never started")
	}
}

func awaitDone(t *testing.T, ch <-chan error) {
	t.Helper()
	select {
	case err := <-ch:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("activity never ended")
	}
}
