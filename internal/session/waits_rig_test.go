package session_test

import (
	"io"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// runWith drives one RunSession like the rig's run, with two hooks: setup
// sees the Temporal test environment before the activity starts, and mid
// runs in its own goroutine while the session runs, so a test stages the
// cluster's or the pod's next state as the session waits for it. mid sees
// done, which closes when the run has ended, and returns when it does.
func runWith(t *testing.T, w *world, in factoryd.SessionInput, parts []string,
	setup func(*testsuite.TestActivityEnvironment), mid func(done <-chan struct{})) (factoryd.SessionResult, error) {
	var res factoryd.SessionResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		var helpers sync.WaitGroup
		helpers.Add(2)
		go func() {
			defer helpers.Done()
			w.runPod(t, done, in.TaskID, parts)
		}()
		if mid != nil {
			go func() {
				defer helpers.Done()
				mid(done)
			}()
		} else {
			helpers.Done()
		}
		defer helpers.Wait()
		defer close(done)
		var suite testsuite.WorkflowTestSuite
		suite.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		env := suite.NewTestActivityEnvironment()
		// the activity's deadline is the session's wall-clock ceiling: a
		// run whose production waits are bubble seconds outlives the
		// environment's short default, so give every run a day of it
		env.SetTestTimeout(24 * time.Hour)
		w.runner.RegisterActivities(env)
		if setup != nil {
			setup(env)
		}
		val, execErr := env.ExecuteActivity(factoryd.ActivityRunSession, in)
		if execErr == nil {
			execErr = val.Get(&res)
		}
		err = execErr
	})
	return res, err
}

// pollFor waits for cond on the bubble's clock, which passes while every
// goroutine of the run waits, and says so when it holds. It returns false
// when the run ended first, so the test reports the run's own error.
func pollFor(t *testing.T, done <-chan struct{}, what string, cond func() bool) bool {
	t.Helper()
	for {
		if cond() {
			return true
		}
		select {
		case <-done:
			return false
		default:
		}
		time.Sleep(10 * time.Millisecond)
	}
}
