package session_test

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
)

// A human's chat message reaches the session that is running: the worker
// gets it as its message step, composed with who speaks, and the delivery
// is recorded on the session's record. An undelivered message answers its
// caller instead of vanishing.
func TestAHumanMessageReachesTheRunningSession(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	// the session runs and never ends on its own: its log stays quiet, so
	// it is live while the message arrives
	logs := commands(0, 2)
	var msgErr error
	synctest.Test(w.t, func(t *testing.T) {
		done := make(chan struct{})
		defer close(done)
		go w.runPod(t, done, "t1", []string{logs})
		var suite testsuite.WorkflowTestSuite
		suite.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		env := suite.NewTestActivityEnvironment()
		w.runner.RegisterActivities(env)
		go func() {
			// the worker's brief push is the session's live signal
			for i := 0; i < 60000; i++ {
				if len(w.worker.Briefs()) > 0 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			msgErr = w.runner.MessageSession(context.Background(), "t1", "sebastian", "also fix the lint error")
		}()
		val, execErr := env.ExecuteActivity(factoryd.ActivityRunSession, factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"})
		if execErr == nil {
			var res factoryd.SessionResult
			_ = val.Get(&res)
		}
		_ = execErr
	})
	if msgErr != nil {
		t.Fatalf("MessageSession: %v", msgErr)
	}
	if !slices.Contains(w.worker.Steps(), "message-responder-human") {
		t.Fatalf("worker steps = %q, want the human's message step", w.worker.Steps())
	}
	joined := strings.Join(w.worker.Posts(), "\n")
	if !strings.Contains(joined, "sebastian, a writer of this project") || !strings.Contains(joined, "also fix the lint error") {
		t.Fatalf("the worker saw %q, want the composed message", joined)
	}
	timeline := timelineOf(t, w, "t1")
	if !strings.Contains(timeline, `"step":"message"`) || !strings.Contains(timeline, `"from":"sebastian"`) {
		t.Fatalf("the record lacks the delivery: %s", timeline)
	}
}
