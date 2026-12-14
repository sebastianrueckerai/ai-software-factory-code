package session_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// runWithPodStatus drives one RunSession whose pod gets the given status as
// soon as it exists, as the kubelet and the scheduler report a pod that does
// not run: a phase, container states, conditions.
func runWithPodStatus(t *testing.T, w *world, in factoryd.SessionInput, status map[string]any) (factoryd.SessionResult, error) {
	var res factoryd.SessionResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		go func() {
			ns := "factory-agents-" + in.TaskID
			for {
				select {
				case <-done:
					return
				default:
				}
				if pods := w.podsOf(ns); len(pods) > 0 {
					pod := pods[len(pods)-1]
					o, _ := w.kube.Object(pod)
					o["status"] = status
					b, _ := json.Marshal(o)
					w.kube.Put(pod, string(b))
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		defer close(done)
		var suite testsuite.WorkflowTestSuite
		suite.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		env := suite.NewTestActivityEnvironment()
		env.SetTestTimeout(24 * time.Hour)
		w.runner.RegisterActivities(env)
		val, execErr := env.ExecuteActivity(factoryd.ActivityRunSession, in)
		if execErr == nil {
			execErr = val.Get(&res)
		}
		err = execErr
	})
	return res, err
}
