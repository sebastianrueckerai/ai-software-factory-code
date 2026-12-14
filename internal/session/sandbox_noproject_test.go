package session_test

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
)

// runActivity calls the runner's RunSession activity with no pod worker at
// all: the refusals end before the sandbox has a pod.
func runActivity(t *testing.T, w *world, in factoryd.SessionInput) error {
	t.Helper()
	var err error
	synctest.Test(t, func(t *testing.T) {
		var suite testsuite.WorkflowTestSuite
		suite.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		env := suite.NewTestActivityEnvironment()
		w.runner.RegisterActivities(env)
		_, err = env.ExecuteActivity(factoryd.ActivityRunSession, in)
	})
	return err
}

// A session of a repository no project serves refuses for good and builds
// no sandbox: the card ends instead of looping on a sandbox it cannot have.
func TestASessionOfARepositoryNoProjectServesRefusesAndBuildsNoSandbox(t *testing.T) {
	w := newWorldStore(t, true)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	err := runActivity(t, w, factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"})
	if err == nil || !strings.Contains(err.Error(), "type: terminal") || !strings.Contains(err.Error(), "repository "+repo+" is no project's") {
		t.Fatalf("RunSession = %v, want a terminal refusal naming the repository", err)
	}
	if len(w.nsPolicy) != 0 || len(w.podSpecs) != 0 {
		t.Fatalf("the refusal built %d namespace objects and %d pods, want none", len(w.nsPolicy), len(w.podSpecs))
	}
}
