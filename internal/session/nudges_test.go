package session_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// A human's chat message reaches the session that is running: the worker
// gets it as its message step, composed with who speaks, and the delivery
// is recorded on the session's record. An undelivered message answers its
// caller instead of vanishing.
func TestAHumanMessageReachesTheRunningSession(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	// the session is live while the message arrives, and ends after it
	logs := commands(0, 2)
	var msgErr error
	if _, err := w.drive(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, func() error {
		// the worker's brief push is the session's live signal
		if err := waitBrief(w); err != nil {
			return err
		}
		msgErr = w.runner.MessageSession(context.Background(), "t1", "sebastian", "also fix the lint error")
		w.moreLog("t1", resultLine(true, "done")+"\n")
		return nil
	}, logs); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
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
