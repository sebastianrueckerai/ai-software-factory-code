package gates_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"go.temporal.io/sdk/interceptor"

	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// g6watchEnv is a test activity environment whose activities run under the
// watch g, over the rig's runner's registered activities when register is
// set.
func g6watchEnv(t *testing.T, g *factoryd.GateWatch, register func(*testsuite.TestActivityEnvironment)) *testsuite.TestActivityEnvironment {
	t.Helper()
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{g}})
	if register != nil {
		register(env)
	}
	return env
}

// g6hold runs for d, or until the context ends.
func g6hold(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// g6hour bounds every activity at an hour.
func g6hour(context.Context, string, int64, int) time.Duration { return time.Hour }

// A tell that finds the timer fired is kept for the wait: the audit of
// five parts past a 30ms bound trips once, and the waves' tells raise no
// second trip.
